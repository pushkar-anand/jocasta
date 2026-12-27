package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"time"

	"github.com/pushkar-anand/jocasta/internal/db/dbtype"
	"github.com/pushkar-anand/jocasta/internal/hosts"
	"github.com/pushkar-anand/jocasta/pkg/unifi"
)

// uniFiPrefix puts an instance key in a namespace. So it cannot collide with
// the key of a different source kind.
const uniFiPrefix = "unifi:"

// UniFi reads the devices that a UniFi Network Application knows.
//
// It reads two tables. The clients are the devices that connect to the
// network. They do not include the gateway, switches and access points that
// make the network. Those come from the table of managed devices.
type UniFi struct {
	name   string
	client *unifi.UniFi
	logger *slog.Logger

	// now is a field, so tests can fix the timestamp of their facts.
	now func() time.Time
}

// ErrNoUniFiName refuses a missing name. The name is a database key. With one
// default, the facts of two applications would go under one source.
var ErrNoUniFiName = errors.New("plugin: unifi instance has no name")

// NewUniFi builds the plugin for one site. name is the instance key from
// config, such as "gateway".
//
// It does no I/O. So if the application is down at startup, the server still
// starts and tries again later.
func NewUniFi(name string, client *unifi.UniFi, log *slog.Logger) (*UniFi, error) {
	if name == "" {
		return nil, ErrNoUniFiName
	}

	if client == nil {
		return nil, fmt.Errorf("plugin: unifi %q has no client", name)
	}

	if log == nil {
		log = slog.Default()
	}

	return &UniFi{
		name:   uniFiPrefix + name,
		client: client,
		logger: log.With(slog.String("plugin", uniFiPrefix+name)),
		now:    time.Now,
	}, nil
}

// Name returns the configured name of the plugin.
func (u *UniFi) Name() string { return u.name }

// Kind identifies this plugin as a router source.
func (u *UniFi) Kind() dbtype.SourceKind { return dbtype.SourceRouter }

// Discover merges the clients and the managed devices into one fact for each
// device and address.
func (u *UniFi) Discover(ctx context.Context) ([]Fact, error) {
	clients, err := u.client.Clients(ctx)
	if err != nil {
		return nil, fmt.Errorf("read clients: %w", classifyUniFi(err))
	}

	devices, err := u.client.Devices(ctx)
	if err != nil {
		return nil, fmt.Errorf("read devices: %w", classifyUniFi(err))
	}

	c := make(claims)

	u.collectClients(ctx, c, clients)
	u.collectDevices(ctx, c, devices)

	return buildFacts(ctx, u.logger, u.now(), c)
}

// collectClients reads the connected clients into c. The application lists
// only clients that are connected now. So each is a sighting.
//
// A client that connected a moment ago has no address yet. A later read finds
// it with one.
func (u *UniFi) collectClients(ctx context.Context, c claims, clients []unifi.Client) {
	for _, cl := range clients {
		d, ok := u.draft(ctx, c, cl.MAC, cl.IP)
		if !ok {
			continue
		}

		d.present = true

		// A person chose the first name, as with a static lease. The device
		// asked for the second, as with a dynamic lease.
		if name, ok := hosts.CleanName(cl.Name); ok {
			d.hostname = name
			d.nameFrom = dbtype.HostnameFromDHCPStatic
		} else if name, ok := hosts.CleanName(cl.Hostname); ok {
			d.hostname = name
			d.nameFrom = dbtype.HostnameFromDHCPLease
		}

		if !cl.IsWired {
			d.set("ssid", cl.SSID)
		}
	}
}

// collectDevices reads the gateway, switches and access points into c.
func (u *UniFi) collectDevices(ctx context.Context, c claims, devices []unifi.Device) {
	for _, dev := range devices {
		if !dev.Gateway() {
			u.collectDevice(ctx, c, dev, dev.MAC, dev.IP)

			continue
		}

		// A gateway has an address on each network that it serves. A sweep that
		// reaches it through a different segment sees an address with no
		// hardware. So without these, the gateway would be one device for each
		// segment. Its management address can be the public one, on a link that
		// it does not serve, so that address is left out.
		for _, n := range dev.Networks {
			p, err := netip.ParsePrefix(n.IPSubnet)
			if err != nil || !n.Local() {
				continue
			}

			u.collectDevice(ctx, c, dev, cmp.Or(n.MAC, dev.MAC), p.Addr().String())
		}
	}
}

// collectDevice reads one address of a managed device into c.
func (u *UniFi) collectDevice(ctx context.Context, c claims, dev unifi.Device, mac, addr string) {
	d, ok := u.draft(ctx, c, mac, addr)
	if !ok {
		return
	}

	d.present = d.present || dev.Connected()

	if name, ok := hosts.CleanName(dev.Name); ok {
		d.hostname = name
		d.nameFrom = dbtype.HostnameFromDHCPStatic
	}
}

// draft returns the draft for a hardware address at an address. ok is false
// when either cannot identify a device.
func (u *UniFi) draft(ctx context.Context, c claims, rawMAC, rawAddr string) (d *draft, ok bool) {
	mac, macOK := hosts.CanonicalMAC(rawMAC)
	addr, addrOK := deviceAddr(rawAddr)

	if !macOK || mac == "" || !addrOK {
		u.logger.DebugContext(ctx, "ignoring a device without a usable address",
			slog.String("address", rawAddr),
			slog.String("mac", rawMAC),
		)

		return nil, false
	}

	return draftFor(c, claimKey{mac: mac, addr: addr}), true
}

// Networks reads the segments of the site.
func (u *UniFi) Networks(ctx context.Context) ([]Network, error) {
	nets, err := u.client.Networks(ctx)
	if err != nil {
		return nil, fmt.Errorf("read networks: %w", classifyUniFi(err))
	}

	return buildUniFiNetworks(nets), nil
}

// buildUniFiNetworks turns the configured networks into segments. It leaves
// out uplinks, VPNs and networks that are off.
func buildUniFiNetworks(nets []unifi.Network) []Network {
	// Sort before the walk. So if two networks have one prefix, the same
	// network names it on every run.
	nets = slices.Clone(nets)
	slices.SortFunc(nets, func(a, b unifi.Network) int { return cmp.Compare(a.Name, b.Name) })

	seen := make(map[netip.Prefix]struct{})

	var out []Network

	for _, n := range nets {
		if !n.Local() {
			continue
		}

		p, ok := segment(n.IPSubnet)
		if !ok {
			continue
		}

		if _, dup := seen[p]; dup {
			continue
		}

		seen[p] = struct{}{}

		out = append(out, Network{Prefix: p, Name: n.Name, VLAN: int(n.VLAN)})
	}

	return out
}

// classifyUniFi maps the errors of the client to the errors of this package.
// So no caller needs to import pkg/unifi to tell a failure that a retry can
// fix from one that needs a person. ErrNotFound stays unmapped, because it is
// neither. Usually, it is a site name that the application does not have.
func classifyUniFi(err error) error {
	switch {
	case errors.Is(err, unifi.ErrUnauthorized):
		return fmt.Errorf("%w: %w", ErrAuth, err)
	case errors.Is(err, unifi.ErrUnreachable), errors.Is(err, unifi.ErrTLS):
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	default:
		return err
	}
}

var (
	_ Plugin            = (*UniFi)(nil)
	_ HostDiscoverer    = (*UniFi)(nil)
	_ NetworkDiscoverer = (*UniFi)(nil)
)
