// Package scanner finds hosts on a network. It sweeps an address range with
// ICMP echo requests. With [MethodARP], a host that answers only ARP also
// counts. The package adds a MAC address and a hostname to each host that
// answers. The hostname comes from reverse DNS. If that fails, it comes from
// the host itself, over mDNS, NetBIOS, DNS-SD or SSDP.
package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pushkar-anand/build-with-go/logger"
	"github.com/pushkar-anand/jocasta/internal/db/dbtype"
	"github.com/pushkar-anand/jocasta/internal/hosts"
	"github.com/pushkar-anand/jocasta/pkg/cidr"
)

// ErrPrefixTooLarge is returned for a range so wide that a sweep of it is
// almost certainly a mistake.
var ErrPrefixTooLarge = errors.New("prefix too large to sweep")

// maxSweepHosts limits a single sweep. A /16 is 65k probes, which is already
// slow and loud. Anything wider is almost certainly a mistyped prefix. The
// limit is a policy of this scanner, so it is here.
const maxSweepHosts = 65536

// Host is an address that answered a sweep. The embedded [hosts.Host] has the
// identifying details. So a sweep and a plugin describe the same device in the
// same way. This type adds what only a probe can know.
type Host struct {
	*hosts.Host

	// RTT is how long the address took to answer an echo request. It means
	// nothing when ARPOnly is set.
	RTT time.Duration

	// ARPOnly marks an address that answered ARP but no echo request.
	ARPOnly bool

	// SeenAt is when the sweep ran. It is taken once for the whole sweep. So
	// every host that it found has the same observation time.
	SeenAt time.Time

	// Self marks an address of the host that runs the scan. The embedded
	// Interface names the interface that has it. Both are empty for every
	// other host, because its interfaces are not visible from here.
	Self bool

	// NameSource is how the sweep learned the name of the embedded host. It is
	// empty when the host has no name.
	NameSource dbtype.HostnameSource

	// Services are what the address advertised over DNS-SD during the sweep,
	// sorted by type and instance. They are empty when it advertised nothing,
	// or the browse is off.
	Services []hosts.Service
}

// MarshalJSON writes the fields of the sweep with the fields of the embedded
// host. Without it, Go promotes [hosts.Host.MarshalJSON]. That method drops
// every field of Host itself, with no warning.
func (h Host) MarshalJSON() ([]byte, error) {
	// A host that sent no echo reply has no time to report, so the field is
	// absent.
	var rtt *time.Duration
	if !h.ARPOnly {
		rtt = &h.RTT
	}

	return json.Marshal(struct {
		Addr       netip.Addr      `json:"addr"`
		MAC        string          `json:"mac,omitempty"`
		Hostname   string          `json:"hostname,omitempty"`
		NameSource string          `json:"name_source,omitempty"`
		RTT        *time.Duration  `json:"rtt,omitempty"`
		ARPOnly    bool            `json:"arp_only,omitempty"`
		SeenAt     time.Time       `json:"seen_at"`
		Vendor     string          `json:"vendor,omitempty"`
		Randomised bool            `json:"randomised,omitempty"`
		Self       bool            `json:"self,omitempty"`
		Interface  string          `json:"interface,omitempty"`
		Services   []hosts.Service `json:"services,omitempty"`
	}{
		Addr:       h.Address(),
		MAC:        h.MAC,
		Hostname:   h.Hostname(),
		NameSource: string(h.NameSource),
		RTT:        rtt,
		ARPOnly:    h.ARPOnly,
		SeenAt:     h.SeenAt,
		Vendor:     h.ShortName(),
		Randomised: h.Randomised(),
		Self:       h.Self,
		Interface:  h.Interface,
		Services:   h.Services,
	})
}

// Scanner sweeps address ranges. It holds no state for each scan. So a single
// instance is safe for concurrent use.
type Scanner struct {
	log *slog.Logger

	// method is what counts as proof that a host is up.
	method Method

	// rounds is how many times the sweep probes an address before it calls it
	// dead. A single lost packet on a busy wireless VLAN must not retire a
	// host.
	rounds int

	// wait is how long to read replies after the final probe. Cheap IoT
	// devices can take more than a second to answer. So a short window would
	// report them as down.
	wait time.Duration

	// rate limits probes per second. So a large sweep does not arrive as a
	// burst that a switch or a cheap IoT device sees as a flood.
	rate int

	resolveNames   bool
	resolveMACs    bool
	resolveMDNS    bool
	resolveNetBIOS bool
	resolveDNSSD   bool
	resolveSSDP    bool

	// mdnsPort, netbiosPort, dnssdGroup and ssdpGroup are where the queries of
	// each protocol go. A test points them at its own responder.
	mdnsPort    uint16
	netbiosPort uint16
	dnssdGroup  netip.AddrPort
	ssdpGroup   netip.AddrPort

	// proxied has each hardware address that a sweep ignored as an ARP proxy.
	// So only the first sweep that finds one logs it as a warning.
	proxied sync.Map

	// dnssdFailed is set while DNS-SD browses keep failing, as ssdpFailed is
	// for SSDP searches.
	dnssdFailed atomic.Bool

	// ssdpFailed is set while SSDP searches keep failing. So only the first
	// failure in a series is logged as a warning. A search that works clears
	// it.
	ssdpFailed atomic.Bool
}

// Option configures a Scanner.
type Option func(*Scanner)

// WithMethod sets what counts as proof that a host is up. The default is
// MethodICMP.
func WithMethod(m Method) Option {
	return func(s *Scanner) { s.method = m }
}

// WithRounds sets how many probes an address gets before it counts as down.
func WithRounds(n int) Option {
	return func(s *Scanner) {
		if n > 0 {
			s.rounds = n
		}
	}
}

// WithWait sets how long to listen for replies after the last probe.
func WithWait(d time.Duration) Option {
	return func(s *Scanner) {
		if d > 0 {
			s.wait = d
		}
	}
}

// WithRate sets the maximum number of probes each second.
func WithRate(n int) Option {
	return func(s *Scanner) {
		if n > 0 {
			s.rate = n
		}
	}
}

// WithNameResolution controls reverse-DNS lookups for hosts that answered.
func WithNameResolution(v bool) Option {
	return func(s *Scanner) { s.resolveNames = v }
}

// WithMDNSResolution controls the mDNS name query. The sweep asks each host
// that answered and has no reverse DNS name. With reverse DNS off, that is
// every host that answered.
func WithMDNSResolution(v bool) Option {
	return func(s *Scanner) { s.resolveMDNS = v }
}

// WithNetBIOSResolution controls the NetBIOS name query. The sweep asks each
// host that answered and has no name from reverse DNS or mDNS.
func WithNetBIOSResolution(v bool) Option {
	return func(s *Scanner) { s.resolveNetBIOS = v }
}

// WithDNSSDResolution controls the DNS-SD browse of the services of hosts that
// answered. A host with no name from reverse DNS, mDNS or NetBIOS gets the
// name that it gives its services.
func WithDNSSDResolution(v bool) Option {
	return func(s *Scanner) { s.resolveDNSSD = v }
}

// WithSSDPResolution controls the SSDP name. A host that answered and has no
// name from reverse DNS, mDNS, NetBIOS or DNS-SD gets the friendlyName in its
// UPnP description.
func WithSSDPResolution(v bool) Option {
	return func(s *Scanner) { s.resolveSSDP = v }
}

// WithMACResolution controls ARP-table lookups for hosts that answered.
func WithMACResolution(v bool) Option {
	return func(s *Scanner) { s.resolveMACs = v }
}

// New builds a Scanner with defaults for a home LAN. They are fast enough to
// sweep a /24 in a few seconds. They are also gentle enough for IoT
// firmware.
func New(log *slog.Logger, opts ...Option) *Scanner {
	s := &Scanner{
		log:            log,
		method:         MethodICMP,
		rounds:         2,
		wait:           2 * time.Second,
		rate:           1000,
		resolveNames:   true,
		resolveMACs:    true,
		resolveMDNS:    true,
		resolveNetBIOS: true,
		mdnsPort:       standardMDNSPort,
		netbiosPort:    standardNetBIOSPort,
		resolveDNSSD:   true,
		dnssdGroup:     standardDNSSDGroup,
		resolveSSDP:    true,
		ssdpGroup:      standardSSDPGroup,
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// Scan sweeps every usable address in p, and returns the hosts that answered,
// ordered by address. An empty result with a nil error means that nothing
// answered.
func (s *Scanner) Scan(ctx context.Context, p netip.Prefix) ([]Host, error) {
	count, err := cidr.Count(p)
	if err != nil {
		return nil, err
	}

	if count > maxSweepHosts {
		return nil, fmt.Errorf("%w: %s has %d addresses (max %d)", ErrPrefixTooLarge, p, count, maxSweepHosts)
	}

	targets, err := cidr.Hosts(p)
	if err != nil {
		return nil, err
	}

	s.log.DebugContext(ctx, "starting sweep",
		slog.String("prefix", p.String()),
		slog.Int("targets", count),
	)

	replies, claims, err := s.probe(ctx, targets, count)
	if err != nil {
		return nil, fmt.Errorf("sweep %s: %w", p, err)
	}

	found := s.enrich(ctx, replies, claims, time.Now())

	s.log.DebugContext(ctx, "sweep complete",
		slog.String("prefix", p.String()),
		slog.Int("found", len(found)),
	)

	return found, nil
}

// probe finds the targets that are up. It returns the round-trip time of each
// echo reply. With MethodARP, it also returns the hardware address of each
// target that answered ARP, with or without an echo reply.
func (s *Scanner) probe(
	ctx context.Context,
	targets iter.Seq[netip.Addr],
	count int,
) (map[netip.Addr]time.Duration, map[netip.Addr]string, error) {
	params := sweepParams{
		log:     s.log,
		targets: targets,
		count:   count,
		rounds:  s.rounds,
		wait:    s.wait,
		rate:    s.rate,
	}

	if s.method != MethodARP {
		replies, err := sweep(ctx, params)

		return replies, nil, err
	}

	links, err := onLink()
	if err != nil {
		return nil, nil, err
	}

	near, far := splitOnLink(targets, links)
	replies := make(map[netip.Addr]time.Duration)
	claims := make(map[netip.Addr]string)

	for batch := range slices.Chunk(near, arpBatch) {
		params.targets, params.count = slices.Values(batch), len(batch)
		params.arp = newARPWatch(readNeighbours, batch)

		found, err := sweep(ctx, params)
		if err != nil {
			return nil, nil, err
		}

		maps.Copy(replies, found)
		maps.Copy(claims, params.arp.take())
	}

	for mac, n := range dropProxied(claims, replies) {
		level := slog.LevelWarn
		if _, seen := s.proxied.LoadOrStore(mac, struct{}{}); seen {
			level = slog.LevelDebug
		}

		s.log.LogAttrs(ctx, level, "ignoring addresses that one device answers ARP for; it looks like proxy ARP",
			slog.String("mac", mac),
			slog.Int("addresses", n),
		)
	}

	// No ARP answer comes from behind a router. There, only an echo reply
	// counts.
	params.targets, params.count, params.arp = slices.Values(far), len(far), nil

	found, err := sweep(ctx, params)
	if err != nil {
		return nil, nil, err
	}

	maps.Copy(replies, found)

	return replies, claims, nil
}

// splitOnLink divides targets into those that one of links contains, and the
// others.
func splitOnLink(targets iter.Seq[netip.Addr], links []netip.Prefix) (near, far []netip.Addr) {
	for addr := range targets {
		if slices.ContainsFunc(links, func(p netip.Prefix) bool { return p.Contains(addr) }) {
			near = append(near, addr)
		} else {
			far = append(far, addr)
		}
	}

	return near, far
}

// enrich turns the addresses that answered into hosts. It adds what only a
// probe knows to what [hosts.BuildHost] can find. replies and claims are the
// results of probe. at is the time of every host. So one sweep is one
// observation.
func (s *Scanner) enrich(
	ctx context.Context,
	replies map[netip.Addr]time.Duration,
	claims map[netip.Addr]string,
	at time.Time,
) []Host {
	up := make(map[netip.Addr]struct{}, len(replies)+len(claims))

	for addr := range replies {
		up[addr] = struct{}{}
	}

	for addr := range claims {
		up[addr] = struct{}{}
	}

	ordered := slices.SortedFunc(maps.Keys(up), netip.Addr.Compare)

	// Hardware first. A host gets its vendor from its MAC at build time. So
	// the MAC must be known before the host is built.
	var (
		table map[netip.Addr]string
		local map[netip.Addr]localInterface
	)

	if s.resolveMACs {
		table, local = s.hardware(ctx)

		// The kernel can delete an entry before the sweep ends. So the answers
		// that the sweep saw win over the table.
		maps.Copy(table, claims)
	}

	inputs := make([]hosts.HostInput, len(ordered))
	self := make(map[netip.Addr]bool, len(local))

	for i, addr := range ordered {
		mac, iface, own := hardwareFor(addr, table, local)
		if own {
			self[addr] = true
		}

		inputs[i] = hosts.HostInput{
			IP:          addr.String(),
			MAC:         mac,
			Interface:   iface,
			ResolveName: s.resolveNames,
		}
	}

	// An address that answered is a finding of the sweep. So if enrichment
	// fails for one host, the sweep keeps the others. Both source tables
	// already parsed every MAC that they give. So little can fail.
	built, err := hosts.BulkBuild(ctx, inputs)
	if err != nil {
		s.log.WarnContext(ctx, "some hosts could not be enriched", logger.Err(err))
	}

	found := make([]Host, 0, len(built))

	for _, h := range built {
		addr := h.Address()

		rtt, echoed := replies[addr]

		host := Host{Host: h, RTT: rtt, ARPOnly: !echoed, SeenAt: at, Self: self[addr]}
		if h.Hostname() != "" {
			host.NameSource = dbtype.HostnameFromDNS
		}

		found = append(found, host)
	}

	if s.resolveMDNS {
		s.nameOver(ctx, found, s.perHost(mdns, s.mdnsPort), dbtype.HostnameFromMDNS)
	}

	if s.resolveNetBIOS {
		s.nameOver(ctx, found, s.perHost(netbios, s.netbiosPort), dbtype.HostnameFromNetBIOS)
	}

	if s.resolveDNSSD {
		s.browseServices(ctx, found)
	}

	if s.resolveSSDP {
		s.nameOver(ctx, found, s.ssdpLookup, dbtype.HostnameFromSSDP)
	}

	return found
}

// perHost returns the lookup that sends the query of proto to port on each
// host.
func (s *Scanner) perHost(proto nameProtocol, port uint16) nameLookup {
	return func(ctx context.Context, addrs []netip.Addr) (map[netip.Addr]string, error) {
		return askNames(ctx, proto, addrs, port, s.rate, askWait)
	}
}

// ssdpLookup names addrs after their UPnP friendlyName, from one SSDP search. A
// machine that cannot send the search fails on every sweep. An example is a
// machine without a route for multicast. So it returns only the first failure
// in each series. It logs the others at debug level.
func (s *Scanner) ssdpLookup(ctx context.Context, addrs []netip.Addr) (map[netip.Addr]string, error) {
	names, err := askSSDP(ctx, s.ssdpGroup, addrs, ssdpWait)
	if err == nil {
		s.ssdpFailed.Store(false)

		return names, nil
	}

	if ctx.Err() == nil && !s.ssdpFailed.CompareAndSwap(false, true) {
		s.log.DebugContext(ctx, "could not ask hosts for their names over SSDP", logger.Err(err))

		return names, nil
	}

	return names, err
}

// browseServices records on each host in found the services that it advertises
// over DNS-SD. A host that still has no name gets the name that it gives its
// services (see dnssdName). The browse covers every host, with or without a
// name, because its services tell what it is. A machine that cannot join the
// mDNS group fails on every sweep. So it logs only the first failure in each
// series as a warning.
func (s *Scanner) browseServices(ctx context.Context, found []Host) {
	addrs := make([]netip.Addr, len(found))

	for i, h := range found {
		addrs[i] = h.Address()
	}

	// The services that arrived before a failure are still answers from the
	// hosts. So keep them.
	services, err := browseDNSSD(ctx, s.dnssdGroup, addrs, dnssdWait)

	switch {
	case err == nil:
		s.dnssdFailed.Store(false)
	case ctx.Err() == nil && !s.dnssdFailed.CompareAndSwap(false, true):
		s.log.DebugContext(ctx, "could not browse services over DNS-SD", logger.Err(err))
	default:
		s.log.WarnContext(ctx, "could not browse services over DNS-SD", logger.Err(err))
	}

	for i, h := range found {
		found[i].Services = services[h.Address()]

		if h.Hostname() != "" {
			continue
		}

		if name, ok := dnssdName(found[i].Services); ok {
			found[i].Host = h.Named(name)
			found[i].NameSource = dbtype.HostnameFromDNSSD
		}
	}
}

// nameLookup asks addrs for their names. It returns the names that came back,
// with an error that stopped the lookup early.
type nameLookup func(ctx context.Context, addrs []netip.Addr) (map[netip.Addr]string, error)

// nameOver asks each host in found that has no name for a name, with ask. It
// names each host that answers, with standing as the source of the name. It
// does not ask a host that already has a name, because the lookups run from
// the highest standing down.
func (s *Scanner) nameOver(
	ctx context.Context,
	found []Host,
	ask nameLookup,
	standing dbtype.HostnameSource,
) {
	var nameless []netip.Addr

	for _, h := range found {
		if h.Hostname() == "" {
			nameless = append(nameless, h.Address())
		}
	}

	if len(nameless) == 0 {
		return
	}

	// The names that arrived before a failure are still answers from the
	// hosts. So keep them.
	names, err := ask(ctx, nameless)
	if err != nil {
		s.log.WarnContext(ctx, "could not ask hosts for their names",
			slog.String("standing", string(standing)),
			logger.Err(err),
		)
	}

	for i, h := range found {
		name, ok := names[h.Address()]
		if !ok {
			continue
		}

		found[i].Host = h.Named(name)
		found[i].NameSource = standing
	}
}

// hardware reads the two views of who has an address: the neighbour table of
// the kernel, and the own interfaces of this host. Only on-link hosts are in
// the neighbour table. The sweep reaches an address behind a router through
// the MAC of the router. So a routed network gives no hardware addresses.
//
// If one of them is unreadable, only its MACs are lost. So each falls back to
// an empty map.
func (s *Scanner) hardware(ctx context.Context) (map[netip.Addr]string, map[netip.Addr]localInterface) {
	table, err := neighbours()
	if err != nil {
		s.log.WarnContext(ctx, "could not read neighbour table", logger.Err(err))

		table = map[netip.Addr]string{}
	}

	local, err := localAddrs()
	if err != nil {
		s.log.WarnContext(ctx, "could not read local interfaces", logger.Err(err))

		local = map[netip.Addr]localInterface{}
	}

	return table, local
}

// hardwareFor reports the MAC and interface of an address. It also reports
// whether the address belongs to this host.
//
// A local interface wins over the neighbour table. There, the kernel describes
// its own address. A host never ARPs for itself. So an entry in the table is
// old. An interface with no hardware address still counts as local.
func hardwareFor(
	addr netip.Addr,
	table map[netip.Addr]string,
	local map[netip.Addr]localInterface,
) (mac, iface string, self bool) {
	if l, ok := local[addr]; ok {
		return l.MAC, l.Name, true
	}

	return table[addr], "", false
}
