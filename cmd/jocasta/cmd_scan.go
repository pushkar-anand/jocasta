package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"text/tabwriter"
	"time"

	"github.com/pushkar-anand/build-with-go/validator"
	"github.com/pushkar-anand/jocasta/internal/config"
	"github.com/pushkar-anand/jocasta/internal/inventory"
	"github.com/pushkar-anand/jocasta/internal/scanner"
)

// ScanCmd configures a single sweep and optional inventory update.
type ScanCmd struct {
	Target         string        `arg:"" help:"Target CIDR prefix to sweep, for example 192.0.2.0/24."`
	Method         string        `name:"method" help:"What counts as proof that a host is up: icmp is an echo reply; arp is an echo reply or an ARP answer, and needs Linux." enum:"icmp,arp" default:"icmp"`
	Rate           int           `name:"rate" help:"Maximum ICMP echo probes per second." default:"1000"`
	Rounds         int           `name:"rounds" help:"Probes per address before declaring host down." default:"2"`
	Wait           time.Duration `name:"wait" help:"Wait duration for replies after final probe." default:"2s"`
	ResolveNames   bool          `name:"resolve-names" negatable:"" help:"Resolve hostnames via reverse DNS." default:"true"`
	ResolveMACs    bool          `name:"resolve-macs" negatable:"" help:"Resolve MAC addresses via neighbour table." default:"true"`
	ResolveMDNS    bool          `name:"resolve-mdns" negatable:"" help:"Ask hosts for their names over mDNS when reverse DNS gives none or is turned off." default:"true"`
	ResolveNetBIOS bool          `name:"resolve-netbios" negatable:"" help:"Ask hosts for their names over NetBIOS when reverse DNS and mDNS give none." default:"true"`
	ResolveDNSSD   bool          `name:"resolve-dnssd" negatable:"" help:"Browse the services hosts advertise over DNS-SD, and name each host still without a name after the name it gives them." default:"true"`
	ResolveSSDP    bool          `name:"resolve-ssdp" negatable:"" help:"Take the name of each host still without one from its UPnP friendlyName, found with one SSDP search." default:"true"`
	JSON           bool          `name:"json" help:"Output results as JSON."`
	Save           bool          `name:"save" help:"Record the results in the device inventory."`
	Source         string        `name:"source" help:"Name recorded as the origin of these results. Defaults to scan.source, then this host's name."`
}

// Run sweeps Target and prints the hosts that answered. With Save, it then
// records them in the inventory.
func (s *ScanCmd) Run(
	ctx context.Context,
	cfg *config.Config,
	log *slog.Logger,
	store *inventory.Store,
	_ *validator.Validator,
) error {
	p, err := netip.ParsePrefix(s.Target)
	if err != nil {
		return fmt.Errorf("cannot read CIDR prefix %q; use an address and prefix length, such as 192.0.2.0/24: %w", s.Target, err)
	}

	method, err := scanner.ParseMethod(s.Method)
	if err != nil {
		return fmt.Errorf("--method: %w", err)
	}

	opts := []scanner.Option{
		scanner.WithMethod(method),
		scanner.WithRate(s.Rate),
		scanner.WithRounds(s.Rounds),
		scanner.WithWait(s.Wait),
		scanner.WithNameResolution(s.ResolveNames),
		scanner.WithMACResolution(s.ResolveMACs),
		scanner.WithMDNSResolution(s.ResolveMDNS),
		scanner.WithNetBIOSResolution(s.ResolveNetBIOS),
		scanner.WithDNSSDResolution(s.ResolveDNSSD),
		scanner.WithSSDPResolution(s.ResolveSSDP),
	}

	sc := scanner.New(log, opts...)

	hosts, err := sc.Scan(ctx, p)
	if err != nil {
		return fmt.Errorf("scan %s: %w", p, err)
	}

	if err := outputScanResults(os.Stdout, hosts, s.JSON); err != nil {
		return err
	}

	if !s.Save {
		return nil
	}

	return s.save(ctx, cfg, log, p, hosts, store)
}

// save records the sweep in the inventory. It runs after the results are
// printed, so the operator still sees them when the database will not open.
func (s *ScanCmd) save(
	ctx context.Context,
	cfg *config.Config,
	log *slog.Logger,
	p netip.Prefix,
	hosts []scanner.Host,
	store *inventory.Store,
) error {
	res, err := store.RecordSweep(ctx, cmp.Or(s.Source, cfg.Scan.Source), p, hosts)
	if err != nil {
		return fmt.Errorf("record sweep: %w", err)
	}

	log.InfoContext(ctx, "recorded sweep",
		slog.Int64("scan", res.ScanID),
		slog.Int("seen", res.Seen),
		slog.Int("discovered", res.Discovered),
		slog.Int("identified", res.Identified),
		slog.Int("merged", res.Merged),
		slog.Int("released", res.Released),
		slog.Int("back", res.Back),
		slog.Int("quiet", res.Quiet),
	)

	return nil
}

// outputScanResults writes hosts as JSON or a table with identity and response
// times. With no hosts, it prints a message instead of the table.
func outputScanResults(w io.Writer, hosts []scanner.Host, asJSON bool) error {
	if asJSON {
		return writeJSON(w, hosts)
	}

	if len(hosts) == 0 {
		_, err := fmt.Fprintln(w, "No responsive hosts found.")
		return err
	}

	// tabwriter holds every row until Flush, so the single check there reports
	// any write failure from the rows below.
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "IP\tMAC\tVENDOR\tHOSTNAME\tRTT\tDETAILS")

	for _, h := range hosts {
		vendor := cmp.Or(h.ShortName(), "-")
		if h.ShortName() == "" && h.Randomised() {
			vendor = "[randomised]"
		}

		details := ""
		if h.Self {
			details = "self"
			if h.Interface != "" {
				details = fmt.Sprintf("self (%s)", h.Interface)
			}
		}

		// Truncate alone renders anything under a microsecond as "0s".
		rtt := h.RTT.Truncate(time.Microsecond).String()

		switch {
		case h.ARPOnly:
			rtt = "-"
		case h.RTT < time.Microsecond:
			rtt = "<1µs"
		}

		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			h.Address(), cmp.Or(h.MAC, "-"), vendor, cmp.Or(h.Hostname(), "-"), rtt, details,
		)
	}

	return tw.Flush()
}
