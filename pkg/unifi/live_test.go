package unifi

import (
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// This test reads the environment that koanf binds to a unifi instance named
// "gateway". So a shell that configures jocasta can run this test without more
// variables.
const (
	hostEnv     = "JOCASTA_PLUGINS__UNIFI__GATEWAY__HOST"
	portEnv     = "JOCASTA_PLUGINS__UNIFI__GATEWAY__PORT"
	apiKeyEnv   = "JOCASTA_PLUGINS__UNIFI__GATEWAY__API_KEY" //nolint:gosec // the name of an environment variable.
	userEnv     = "JOCASTA_PLUGINS__UNIFI__GATEWAY__USER"
	passwordEnv = "JOCASTA_PLUGINS__UNIFI__GATEWAY__PASSWORD" //nolint:gosec // the name of an environment variable.
	siteEnv     = "JOCASTA_PLUGINS__UNIFI__GATEWAY__SITE"
	insecureEnv = "JOCASTA_PLUGINS__UNIFI__GATEWAY__INSECURE"
)

// TestReadLive reads a real application and prints the result. It asserts
// almost nothing, only that the reads succeed. It makes three reads. Without a
// host, it skips, because the rest of the suite must stay hermetic.
//
//	JOCASTA_PLUGINS__UNIFI__GATEWAY__HOST=192.0.2.1 \
//	JOCASTA_PLUGINS__UNIFI__GATEWAY__INSECURE=true \
//	JOCASTA_PLUGINS__UNIFI__GATEWAY__API_KEY=... \
//	go test ./pkg/unifi -run TestReadLive -v
func TestReadLive(t *testing.T) {
	host := os.Getenv(hostEnv)
	if host == "" {
		t.Skipf("set %s to read a real application", hostEnv)
	}

	cfg := &Config{
		Host:     host,
		APIKey:   os.Getenv(apiKeyEnv),
		User:     os.Getenv(userEnv),
		Password: os.Getenv(passwordEnv),
		Site:     os.Getenv(siteEnv),
	}

	if raw := os.Getenv(portEnv); raw != "" {
		port, err := strconv.Atoi(raw)
		require.NoError(t, err)

		cfg.Port = port
	}

	if raw := os.Getenv(insecureEnv); raw != "" {
		insecure, err := strconv.ParseBool(raw)
		require.NoError(t, err)

		cfg.Insecure = insecure
	}

	u, err := New(cfg)
	require.NoError(t, err)

	networks, err := u.Networks(t.Context())
	require.NoError(t, err)

	for _, n := range networks {
		t.Logf("network %-20q purpose=%-12s subnet=%-18s vlan=%d local=%t", n.Name, n.Purpose, n.IPSubnet, n.VLAN, n.Local())
	}

	clients, err := u.Clients(t.Context())
	require.NoError(t, err)

	for _, c := range clients {
		t.Logf("client %-17s %-15s name=%q hostname=%q wired=%t ssid=%q", c.MAC, c.IP, c.Name, c.Hostname, c.IsWired, c.SSID)
	}

	devices, err := u.Devices(t.Context())
	require.NoError(t, err)

	for _, d := range devices {
		t.Logf("device %-17s %-15s %q type=%s gateway=%t connected=%t", d.MAC, d.IP, d.Name, d.Type, d.Gateway(), d.Connected())

		for _, n := range d.Networks {
			t.Logf("  %-20q %s %s local=%t", n.Name, n.MAC, n.IPSubnet, n.Local())
		}
	}
}
