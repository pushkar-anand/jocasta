package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/pushkar-anand/jocasta/internal/config"
	"github.com/pushkar-anand/jocasta/internal/db"
	"github.com/pushkar-anand/jocasta/internal/db/dbtype"
	"github.com/pushkar-anand/jocasta/internal/hosts"
	"github.com/pushkar-anand/jocasta/internal/inventory"
	"github.com/pushkar-anand/jocasta/internal/plugin"
	"github.com/pushkar-anand/jocasta/internal/scanner"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parseCLI(t *testing.T, args []string) (*CLI, *kong.Context, error) {
	t.Helper()

	var cli CLI

	parser, err := buildCLIParser(&cli,
		kong.Exit(func(int) {}),
		kong.Writers(io.Discard, io.Discard),
	)
	require.NoError(t, err)

	kCtx, err := parser.Parse(args)

	return &cli, kCtx, err
}

func TestCLIDefaultServeCommand(t *testing.T) {
	t.Parallel()

	cli, kCtx, err := parseCLI(t, []string{})
	require.NoError(t, err)

	assert.Equal(t, "serve", kCtx.Command())
	assert.Equal(t, "jocasta.yaml", cli.ConfigFile)
	assert.Empty(t, cli.LogLevel)
	assert.Empty(t, cli.LogFormat)
	assert.Empty(t, cli.Serve.Host)
	assert.Zero(t, cli.Serve.Port)
}

func TestCLIServeFlags(t *testing.T) {
	t.Parallel()

	cli, kCtx, err := parseCLI(t, []string{
		"-c", "custom.yaml",
		"--log-level", "debug",
		"--log-format", "json",
		"serve",
		"--host", "0.0.0.0",
		"-p", "9090",
	})
	require.NoError(t, err)

	assert.Equal(t, "serve", kCtx.Command())
	assert.Equal(t, "custom.yaml", cli.ConfigFile)
	assert.Equal(t, "debug", cli.LogLevel)
	assert.Equal(t, "json", cli.LogFormat)
	assert.Equal(t, "0.0.0.0", cli.Serve.Host)
	assert.Equal(t, 9090, cli.Serve.Port)
}

func TestCLIVersionCommand(t *testing.T) {
	t.Parallel()

	_, kCtx, err := parseCLI(t, []string{"version"})
	require.NoError(t, err)

	assert.Equal(t, "version", kCtx.Command())
}

func TestCLIScanCommandDefaults(t *testing.T) {
	t.Parallel()

	cli, kCtx, err := parseCLI(t, []string{"scan", "192.0.2.0/24"})
	require.NoError(t, err)

	assert.Equal(t, "scan <target>", kCtx.Command())
	assert.Equal(t, "192.0.2.0/24", cli.Scan.Target)
	assert.Equal(t, "icmp", cli.Scan.Method)
	assert.Equal(t, 1000, cli.Scan.Rate)
	assert.Equal(t, 2, cli.Scan.Rounds)
	assert.Equal(t, 2*time.Second, cli.Scan.Wait)
	assert.True(t, cli.Scan.ResolveNames)
	assert.True(t, cli.Scan.ResolveMACs)
	assert.True(t, cli.Scan.ResolveMDNS)
	assert.True(t, cli.Scan.ResolveNetBIOS)
	assert.True(t, cli.Scan.ResolveDNSSD)
	assert.True(t, cli.Scan.ResolveSSDP)
	assert.False(t, cli.Scan.JSON)
}

func TestCLIScanCommandCustomFlags(t *testing.T) {
	t.Parallel()

	cli, kCtx, err := parseCLI(t, []string{
		"scan", "198.51.100.0/24",
		"--method", "arp",
		"--rate", "500",
		"--rounds", "5",
		"--wait", "500ms",
		"--no-resolve-names",
		"--no-resolve-macs",
		"--no-resolve-mdns",
		"--no-resolve-netbios",
		"--no-resolve-dnssd",
		"--no-resolve-ssdp",
		"--json",
	})
	require.NoError(t, err)

	assert.Equal(t, "scan <target>", kCtx.Command())
	assert.Equal(t, "198.51.100.0/24", cli.Scan.Target)
	assert.Equal(t, "arp", cli.Scan.Method)
	assert.Equal(t, 500, cli.Scan.Rate)
	assert.Equal(t, 5, cli.Scan.Rounds)
	assert.Equal(t, 500*time.Millisecond, cli.Scan.Wait)
	assert.False(t, cli.Scan.ResolveNames)
	assert.False(t, cli.Scan.ResolveMACs)
	assert.False(t, cli.Scan.ResolveMDNS)
	assert.False(t, cli.Scan.ResolveNetBIOS)
	assert.False(t, cli.Scan.ResolveDNSSD)
	assert.False(t, cli.Scan.ResolveSSDP)
	assert.True(t, cli.Scan.JSON)
}

func TestCLIScanCommandMissingTarget(t *testing.T) {
	t.Parallel()

	_, _, err := parseCLI(t, []string{"scan"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected \"<target>\"")
}

func TestCLIPortsCommandDefaults(t *testing.T) {
	t.Parallel()

	cli, kCtx, err := parseCLI(t, []string{"ports", "192.0.2.10"})
	require.NoError(t, err)

	assert.Equal(t, "ports <target>", kCtx.Command())
	assert.Equal(t, "192.0.2.10", cli.Ports.Target)
	assert.Empty(t, cli.Ports.Ports)
	assert.Equal(t, 500*time.Millisecond, cli.Ports.Timeout)
	assert.Equal(t, scanner.DefaultConcurrency, cli.Ports.Concurrency)
	assert.False(t, cli.Ports.JSON)
}

func TestCLIPortsCommandCustomFlags(t *testing.T) {
	t.Parallel()

	cli, kCtx, err := parseCLI(t, []string{
		"ports", "192.0.2.0/24",
		"--ports", "22,80,8000-8100",
		"--timeout", "1s",
		"--concurrency", "200",
		"--json",
	})
	require.NoError(t, err)

	assert.Equal(t, "ports <target>", kCtx.Command())
	assert.Equal(t, "192.0.2.0/24", cli.Ports.Target)
	assert.Equal(t, "22,80,8000-8100", cli.Ports.Ports)
	assert.Equal(t, time.Second, cli.Ports.Timeout)
	assert.Equal(t, 200, cli.Ports.Concurrency)
	assert.True(t, cli.Ports.JSON)
}

func TestCLIPortsCommandTargetIsOptional(t *testing.T) {
	t.Parallel()

	cli, _, err := parseCLI(t, []string{"ports", "--save"})
	require.NoError(t, err)

	assert.Empty(t, cli.Ports.Target)
	assert.True(t, cli.Ports.Save)
}

func TestPortsCmdInvalidTarget(t *testing.T) {
	t.Parallel()

	cmd := PortsCmd{Target: "not-an-address"}
	err := cmd.Run(t.Context(), &config.Config{}, slog.New(slog.DiscardHandler), nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "neither an address nor a CIDR")
}

func TestPortsCmdInvalidPortSpec(t *testing.T) {
	t.Parallel()

	cmd := PortsCmd{Target: "192.0.2.10", Ports: "not-a-port"}
	err := cmd.Run(t.Context(), &config.Config{}, slog.New(slog.DiscardHandler), nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "not a number")
}

// The save path opens a scan, records the results and closes it. It does this
// even when the scan touched no device the inventory holds.
func TestPortsCmdSaveRecordsAScan(t *testing.T) {
	t.Parallel()

	conn, err := db.New(&db.Config{Path: t.TempDir(), Name: "test.db"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	cmd := PortsCmd{
		Target:      "192.0.2.10",
		Ports:       "9",
		Timeout:     20 * time.Millisecond,
		Concurrency: 4,
		Save:        true,
	}

	cfg := &config.Config{}
	cfg.Scan.Source = "test-sweep"

	log := slog.New(slog.DiscardHandler)
	require.NoError(t, cmd.Run(t.Context(), cfg, log, inventory.New(conn, log)))

	var scans int
	require.NoError(t, conn.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM scans WHERE kind = 'PORTS' AND status = 'OK'`).Scan(&scans))
	assert.Equal(t, 1, scans)
}

func TestPortTargetsExpandsPrefix(t *testing.T) {
	t.Parallel()

	got, err := portTargets("192.0.2.0/30")
	require.NoError(t, err)

	assert.Equal(t, []netip.Addr{
		netip.MustParseAddr("192.0.2.1"),
		netip.MustParseAddr("192.0.2.2"),
	}, got)
}

func TestOutputPortScansTable(t *testing.T) {
	t.Parallel()

	results := []scanner.PortScan{
		{
			Addr:    netip.MustParseAddr("192.0.2.10"),
			Open:    []uint16{22, 443},
			Scanned: []uint16{22, 80, 443},
		},
		{Addr: netip.MustParseAddr("192.0.2.11"), Scanned: []uint16{22, 80, 443}},
	}

	var buf bytes.Buffer
	require.NoError(t, outputPortScans(&buf, results, false))

	out := buf.String()
	assert.Contains(t, out, "192.0.2.10")
	assert.Contains(t, out, "22")
	assert.Contains(t, out, "ssh")
	assert.Contains(t, out, "443")
	assert.Contains(t, out, "https")
}

func TestOutputPortScansEmpty(t *testing.T) {
	t.Parallel()

	results := []scanner.PortScan{
		{Addr: netip.MustParseAddr("192.0.2.10"), Scanned: []uint16{22, 80}},
	}

	var buf bytes.Buffer
	require.NoError(t, outputPortScans(&buf, results, false))

	assert.Equal(t, "No open ports found.\n", buf.String())
}

func TestOutputPortScansJSON(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	results := []scanner.PortScan{
		{
			Addr:    netip.MustParseAddr("192.0.2.10"),
			Open:    []uint16{22},
			Scanned: []uint16{22, 80, 443},
			SeenAt:  now,
		},
	}

	var buf bytes.Buffer
	require.NoError(t, outputPortScans(&buf, results, true))

	var decoded []struct {
		Addr string `json:"addr"`
		Open []struct {
			Port    uint16 `json:"port"`
			Service string `json:"service"`
		} `json:"open"`
		Scanned int `json:"scanned"`
	}

	require.NoError(t, json.Unmarshal(buf.Bytes(), &decoded))
	require.Len(t, decoded, 1)
	assert.Equal(t, "192.0.2.10", decoded[0].Addr)
	require.Len(t, decoded[0].Open, 1)
	assert.Equal(t, uint16(22), decoded[0].Open[0].Port)
	assert.Equal(t, "ssh", decoded[0].Open[0].Service)
	assert.Equal(t, 3, decoded[0].Scanned)
}

func TestOutputScanResultsTable(t *testing.T) {
	t.Parallel()

	now := time.Now()
	swept := []scanner.Host{
		{Host: host("192.0.2.1", "00:00:0c:11:22:33", "router.lan", ""), RTT: 1200 * time.Microsecond, SeenAt: now},
		{Host: host("192.0.2.100", "02:00:5e:10:00:01", "", "eth0"), RTT: 500 * time.Microsecond, SeenAt: now, Self: true},
		{Host: host("192.0.2.101", "da:a1:19:00:11:22", "", ""), RTT: 900 * time.Microsecond, SeenAt: now},
	}

	var buf bytes.Buffer

	err := outputScanResults(&buf, swept, false)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "192.0.2.1")
	assert.Contains(t, output, "00:00:0c:11:22:33")
	assert.Contains(t, output, "Cisco")
	assert.Contains(t, output, "router.lan")

	assert.Contains(t, output, "192.0.2.100")
	assert.Contains(t, output, "[randomised]")
	assert.Contains(t, output, "self (eth0)")

	// A locally administered prefix the table names is that vendor's hardware,
	// so the placeholder is only for addresses nothing can name.
	assert.Contains(t, output, "192.0.2.101")
	assert.Contains(t, output, "Google")
}

func TestOutputScanResultsARPOnlyHasNoResponseTime(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	err := outputScanResults(&buf, []scanner.Host{
		{Host: host("192.0.2.1", "00:00:5e:00:53:01", "host-a", ""), ARPOnly: true},
	}, false)
	require.NoError(t, err)

	assert.Regexp(t, `host-a\s+-\s`, buf.String())
	assert.NotContains(t, buf.String(), "µs")
}

func TestOutputScanResultsEmpty(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	err := outputScanResults(&buf, []scanner.Host{}, false)
	require.NoError(t, err)

	assert.Equal(t, "No responsive hosts found.\n", buf.String())
}

func TestOutputScanResultsJSON(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	swept := []scanner.Host{
		{Host: host("192.0.2.1", "00:00:0c:11:22:33", "router.lan", ""), RTT: time.Millisecond, SeenAt: now},
	}

	var buf bytes.Buffer

	err := outputScanResults(&buf, swept, true)
	require.NoError(t, err)

	// Decoded into the wire shape: a Host keeps its enriched values in
	// unexported fields, so decoding back into one would assert against
	// whatever the decoder could not fill in.
	var decoded []struct {
		Addr     string        `json:"addr"`
		MAC      string        `json:"mac"`
		Vendor   string        `json:"vendor"`
		Hostname string        `json:"hostname"`
		RTT      time.Duration `json:"rtt"`
		SeenAt   time.Time     `json:"seen_at"`
	}

	err = json.Unmarshal(buf.Bytes(), &decoded)
	require.NoError(t, err)
	require.Len(t, decoded, 1)
	assert.Equal(t, "192.0.2.1", decoded[0].Addr)
	assert.Equal(t, "00:00:0c:11:22:33", decoded[0].MAC)
	assert.Equal(t, "Cisco", decoded[0].Vendor)
	assert.Equal(t, "router.lan", decoded[0].Hostname)
	assert.Equal(t, time.Millisecond, decoded[0].RTT)
	assert.Equal(t, now.UTC(), decoded[0].SeenAt.UTC())
}

func TestScanCmdInvalidTarget(t *testing.T) {
	t.Parallel()

	cmd := ScanCmd{Target: "invalid-cidr"}
	err := cmd.Run(t.Context(), nil, nil, nil, nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "use an address and prefix length, such as 192.0.2.0/24")
}

// A successful scan needs an ICMP socket, which CI does not grant. So run is
// tested through the failure paths that stop before the sweep.
// internal/scanner's TestSweepLive is the opt-in live sweep.
func TestRunRejectsMissingExplicitConfigFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "absent.yaml")

	err := run([]string{"--config", path, "scan", "127.0.0.1/32"})
	require.Error(t, err)
	assert.ErrorContains(t, err, "absent.yaml")
}

func TestLoadConfigAllowsAbsentDefaultFile(t *testing.T) {
	cfg, err := loadConfig(&CLI{ConfigFile: config.DefaultConfigFile})
	require.NoError(t, err)
	require.NotNil(t, cfg)
}

func TestLoadConfigAppliesLoggingOverrides(t *testing.T) {
	cfg, err := loadConfig(&CLI{
		ConfigFile: config.DefaultConfigFile,
		LogLevel:   "debug",
		LogFormat:  "text",
	})
	require.NoError(t, err)

	assert.Equal(t, "debug", cfg.Logger.Level)
	assert.Equal(t, "text", cfg.Logger.Format)
}

// host builds an enriched host the way a sweep does. A malformed argument is a
// broken test.
func host(ip, mac, hostname, iface string) *hosts.Host {
	h, err := hosts.BuildHost(context.Background(), hosts.HostInput{
		IP:        ip,
		MAC:       mac,
		Hostname:  hostname,
		Interface: iface,
	})
	if err != nil {
		panic(err)
	}

	return h
}

func TestCLIPluginRunCommand(t *testing.T) {
	t.Parallel()

	cli, kCtx, err := parseCLI(t, []string{"plugin", "run", "gateway", "--save", "--json"})
	require.NoError(t, err)

	assert.Equal(t, "plugin run <name>", kCtx.Command())
	assert.Equal(t, "gateway", cli.Plugin.Run.Name)
	assert.True(t, cli.Plugin.Run.Save)
	assert.True(t, cli.Plugin.Run.JSON)
}

func TestCLIPluginRunNeedsAName(t *testing.T) {
	t.Parallel()

	_, _, err := parseCLI(t, []string{"plugin", "run"})
	require.Error(t, err)
}

// The builder skips a disabled instance and sorts the rest. That way a poller
// reads its sources in the same order every cycle.
func TestRouterOSSourcesSkipDisabledInstances(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.RouterOS = map[string]config.RouterOS{
		"rack":    {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "198.51.100.1"}},
		"gateway": {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.1"}},
		"spare":   {Source: config.Source{Enabled: false}, HTTPLogin: config.HTTPLogin{Host: "203.0.113.1"}},
	}

	sources, err := routerSources(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	ds := hostDiscoverers(sources)

	names := make([]string, len(ds))
	for i, d := range ds {
		names[i] = d.Name()
	}

	assert.Equal(t, []string{"routeros:gateway", "routeros:rack"}, names)
}

// A switch or access point is read only for the topology page. The router above
// it lists the devices.
func TestHostDiscoverersLeavesOutTopologyOnlySources(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.RouterOS = map[string]config.RouterOS{
		"gateway":  {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.1"}},
		"switch_a": {Source: config.Source{Enabled: true, TopologyOnly: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.2"}},
	}

	sources, err := routerSources(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	ds := hostDiscoverers(sources)
	require.Len(t, ds, 1)
	assert.Equal(t, "routeros:gateway", ds[0].Name())
}

// Every source that reads topology is read for it, the router and a switch
// alike.
func TestTopologyReadersIncludesEverySource(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.RouterOS = map[string]config.RouterOS{
		"gateway":  {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.1"}},
		"switch_a": {Source: config.Source{Enabled: true, TopologyOnly: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.2"}},
		"spare":    {Source: config.Source{Enabled: false}, HTTPLogin: config.HTTPLogin{Host: "203.0.113.1"}},
	}

	sources, err := routerSources(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	rs := topologyReaders(sources)

	names := make([]string, len(rs))
	for i, r := range rs {
		names[i] = r.Name()
	}

	assert.Equal(t, []string{"routeros:gateway", "routeros:switch_a"}, names)
}

// An OpenWrt router lists its devices beside a RouterOS one, in name order.
func TestHostDiscoverersIncludesOpenWrt(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.RouterOS = map[string]config.RouterOS{
		"gateway": {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.1"}},
	}
	cfg.Plugins.OpenWrt = map[string]config.OpenWrt{
		"attic": {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.3"}},
		"spare": {Source: config.Source{Enabled: false}, HTTPLogin: config.HTTPLogin{Host: "203.0.113.1"}},
	}

	sources, err := routerSources(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	ds := hostDiscoverers(sources)

	names := make([]string, len(ds))
	for i, d := range ds {
		names[i] = d.Name()
	}

	assert.Equal(t, []string{"openwrt:attic", "routeros:gateway"}, names)
}

// `jocasta plugin run` takes the bare instance name, so one name under two
// router kinds is refused.
func TestRouterSourcesRefusesANameUnderTwoKinds(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.RouterOS = map[string]config.RouterOS{"gateway": {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.1"}}}
	cfg.Plugins.OpenWrt = map[string]config.OpenWrt{"gateway": {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.3"}}}

	_, err := routerSources(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.ErrorContains(t, err, `"gateway" is configured under both`)
}

// An OpenWrt access point marked topology_only is read only for what is
// connected to it. Like a RouterOS one, it is left out of device discovery.
func TestOpenWrtTopologyOnlyIsReadForTopologyAlone(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.OpenWrt = map[string]config.OpenWrt{
		"gateway": {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.1"}},
		"attic":   {Source: config.Source{Enabled: true, TopologyOnly: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.3"}},
	}

	sources, err := routerSources(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	ds := hostDiscoverers(sources)
	require.Len(t, ds, 1)
	assert.Equal(t, "openwrt:gateway", ds[0].Name())

	rs := topologyReaders(sources)

	names := make([]string, len(rs))
	for i, r := range rs {
		names[i] = r.Name()
	}

	assert.Equal(t, []string{"openwrt:attic", "openwrt:gateway"}, names)
}

func TestPortsPollerAcceptsABlankSpec(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Scan.Ports.Interval = time.Hour

	pp, err := portsPoller(cfg, slog.New(slog.DiscardHandler), nil)
	require.NoError(t, err)
	assert.Equal(t, time.Hour, pp.Interval())
}

// A spec that will not parse fails startup, before any scan runs.
func TestPortsPollerRejectsABadSpec(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Scan.Ports.Custom = "22,not-a-port"

	_, err := portsPoller(cfg, slog.New(slog.DiscardHandler), nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "scan.ports.custom")
}

// A misconfigured entry is a config error. A source that stayed quiet would
// look exactly like a network with nothing on it.
func TestRouterOSSourcesRejectsAnInstanceWithNoHost(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.RouterOS = map[string]config.RouterOS{
		"gateway": {Source: config.Source{Enabled: true}},
	}

	_, err := routerSources(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gateway")
}

func TestOutputFactsTable(t *testing.T) {
	t.Parallel()

	h, err := hosts.BuildHost(t.Context(), hosts.HostInput{
		IP: "192.0.2.10", MAC: "00:00:5e:00:53:01", Hostname: "host-a.example.com",
	})
	require.NoError(t, err)

	var buf bytes.Buffer
	require.NoError(t, outputFacts(&buf, []plugin.Fact{
		{Host: h, Present: true, HostnameSource: dbtype.HostnameFromDHCPStatic},
	}, false))

	out := buf.String()
	assert.Contains(t, out, "192.0.2.10")
	assert.Contains(t, out, "00:00:5e:00:53:01")
	assert.Contains(t, out, "host-a.example.com")
	assert.Contains(t, out, "DHCP_STATIC")
}

func TestOutputFactsEmpty(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, outputFacts(&buf, nil, false))

	assert.Contains(t, buf.String(), "no devices")
}

func TestOutputTopologyTable(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, outputTopology(&buf, plugin.Topology{
		Identity: "switch-a",
		Own:      []string{"00:00:5e:00:53:a1"},
		Ports:    []plugin.TopologyPort{{Name: "sfp1", Kind: plugin.PortWired, PVID: 1, Tagged: []int{10, 20}, Running: true}},
		Seen:     []plugin.Sighting{{Port: "wifi1", MAC: "00:00:5e:00:53:20", VLAN: 20, WiFi: true, SSID: "iot", Band: "2ghz-ax"}},
		Neighbours: []plugin.Neighbour{{
			Port: "sfp1", MAC: "00:00:5e:00:53:01", Addr: netip.MustParseAddr("192.0.2.1"),
			Identity: "router", Platform: "MikroTik", TheirPort: "ether3",
		}},
	}, false))

	out := buf.String()
	assert.Contains(t, out, "switch-a (switch or access point)")
	assert.Contains(t, out, "10,20")
	assert.Contains(t, out, "iot")
	assert.Contains(t, out, "2ghz-ax")
	assert.Contains(t, out, "router")
	assert.Contains(t, out, "192.0.2.1")
	assert.Contains(t, out, "ether3")
}

// A Technitium source shares the bare-name space with the routers, so one
// name under both is refused.
func TestRouterSourcesRefusesANameUnderRouterAndTechnitium(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.RouterOS = map[string]config.RouterOS{"gateway": {Source: config.Source{Enabled: true}, HTTPLogin: config.HTTPLogin{Host: "192.0.2.1"}}}
	cfg.Plugins.Technitium = map[string]config.Technitium{"gateway": {Enabled: true, Host: "192.0.2.53"}}

	_, err := routerSources(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.ErrorContains(t, err, `"gateway" is configured under both plugins.routeros and plugins.technitium`)
}

// Resolvers of every kind share the bare-name space too.
func TestQueryReadersRefusesANameUnderTwoResolverKinds(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.Technitium = map[string]config.Technitium{"resolver": {Enabled: true, Host: "192.0.2.53"}}
	cfg.Plugins.PiHole = map[string]config.PiHole{"resolver": {Enabled: true, Host: "192.0.2.54"}}

	_, err := queryReaders(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.ErrorContains(t, err, `"resolver" is configured under both plugins.technitium and plugins.pihole`)
}

// Every enabled resolver is read, of every kind, in name order.
func TestQueryReadersBuildsEveryKind(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Plugins.Technitium = map[string]config.Technitium{"b": {Enabled: true, Host: "192.0.2.53"}}
	cfg.Plugins.PiHole = map[string]config.PiHole{
		"a": {Enabled: true, Host: "192.0.2.54"},
		"c": {Host: "192.0.2.55"},
	}
	cfg.Plugins.AdGuard = map[string]config.AdGuard{"d": {Enabled: true, Host: "192.0.2.56"}}

	readers, err := queryReaders(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	var names []string
	for _, r := range readers {
		names = append(names, r.Name())
	}

	assert.Equal(t, []string{"pihole:a", "technitium:b", "adguard:d"}, names)
}

// The lookups table has one row per client and name. Clients are in address
// order, and each client's busiest names come first.
func TestOutputQueriesTable(t *testing.T) {
	t.Parallel()

	a := netip.MustParseAddr("192.0.2.10")
	b := netip.MustParseAddr("192.0.2.9")

	var buf bytes.Buffer
	require.NoError(t, outputQueries(&buf, []plugin.Query{
		{Client: a, Name: "quiet.example.com"},
		{Client: a, Name: "busy.example.com"},
		{Client: a, Name: "busy.example.com", Blocked: true},
		{Client: b, Name: "missing.example.com", Failed: true},
	}, false))

	assert.Equal(t, `CLIENT      NAME                 LOOKUPS  BLOCKED  FAILED
192.0.2.9   missing.example.com  1        0        1
192.0.2.10  busy.example.com     2        1        0
192.0.2.10  quiet.example.com    1        0        0
`, buf.String())
}

func TestOutputQueriesEmpty(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, outputQueries(&buf, nil, false))

	assert.Contains(t, buf.String(), "no lookups")
}
