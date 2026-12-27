package plugin

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pushkar-anand/jocasta/internal/db/dbtype"
	"github.com/pushkar-anand/jocasta/pkg/unifi"
)

// testUniFi builds the plugin for a fake console. rows holds the rows of each
// endpoint. A path that rows does not have answers status.
func testUniFi(t *testing.T, rows map[string]string, status int) *UniFi {
	t.Helper()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			return
		}

		body, ok := rows[strings.TrimPrefix(r.URL.Path, "/proxy/network/api/s/default/")]
		if !ok {
			w.WriteHeader(status)

			return
		}

		_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[` + body + `]}`))
	}))
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	host, rawPort, err := net.SplitHostPort(u.Host)
	require.NoError(t, err)

	port, err := strconv.Atoi(rawPort)
	require.NoError(t, err)

	client, err := unifi.New(&unifi.Config{Host: host, Port: port, APIKey: "test-key", Insecure: true})
	require.NoError(t, err)

	p, err := NewUniFi("gateway", client, nil)
	require.NoError(t, err)

	p.now = func() time.Time { return pinned }

	return p
}

func TestNewUniFi(t *testing.T) {
	t.Parallel()

	p := testUniFi(t, nil, http.StatusNotFound)
	assert.Equal(t, "unifi:gateway", p.Name())
	assert.Equal(t, dbtype.SourceRouter, p.Kind())

	_, err := NewUniFi("", p.client, nil)
	require.ErrorIs(t, err, ErrNoUniFiName)

	_, err = NewUniFi("gateway", nil, nil)
	require.Error(t, err)
}

func TestUniFiDiscoverMapsClients(t *testing.T) {
	t.Parallel()

	p := testUniFi(t, map[string]string{
		"stat/device": "",
		"stat/sta": `
			{"mac":"00:00:5E:00:53:10","ip":"192.0.2.10","name":"Desk","hostname":"host-a","is_wired":true,"essid":"old"},
			{"mac":"00:00:5e:00:53:11","ip":"198.51.100.11","hostname":"host-b","is_wired":false,"essid":"example"},
			{"mac":"00:00:5e:00:53:12","ip":"198.51.100.12"},
			{"mac":"00:00:5e:00:53:13","hostname":"host-d","last_ip":"192.0.2.13"},
			{"mac":"","ip":"192.0.2.14"},
			{"mac":"not-a-mac","ip":"192.0.2.15"},
			{"mac":"00:00:5e:00:53:16","ip":"169.254.0.16"}`,
	}, http.StatusNotFound)

	facts, err := p.Discover(t.Context())
	require.NoError(t, err)
	require.Len(t, facts, 3, "a client without a usable address is left out")

	named := factAt(t, facts, "192.0.2.10")
	assert.Equal(t, "00:00:5e:00:53:10", named.Host.MAC)
	assert.Equal(t, "Desk", named.Host.Hostname())
	assert.Equal(t, dbtype.HostnameFromDHCPStatic, named.HostnameSource)
	assert.True(t, named.Present)
	assert.Equal(t, pinned, named.SeenAt)
	assert.Empty(t, named.Detail, "a wired client has no Wi-Fi network")

	asked := factAt(t, facts, "198.51.100.11")
	assert.Equal(t, "host-b", asked.Host.Hostname())
	assert.Equal(t, dbtype.HostnameFromDHCPLease, asked.HostnameSource)
	assert.Equal(t, map[string]string{"ssid": "example"}, asked.Detail)

	unnamed := factAt(t, facts, "198.51.100.12")
	assert.Empty(t, unnamed.Host.Hostname())
	assert.Empty(t, unnamed.HostnameSource)
}

func TestUniFiDiscoverMapsManagedDevices(t *testing.T) {
	t.Parallel()

	p := testUniFi(t, map[string]string{
		"stat/sta": "",
		"stat/device": `
			{"mac":"00:00:5e:00:53:01","name":"Gateway","type":"udm","ip":"203.0.113.5","state":1,"network_table":[
				{"name":"Default","purpose":"corporate","mac":"00:00:5e:00:53:02","ip_subnet":"192.0.2.1/24"},
				{"name":"IoT","purpose":"corporate","ip_subnet":"198.51.100.1/24"},
				{"name":"WAN","purpose":"wan","ip_subnet":"203.0.113.5/24"},
				{"name":"Tagged","purpose":"vlan-only"}]},
			{"mac":"00:00:5e:00:53:03","name":"Rack","type":"usw","ip":"192.0.2.3","state":1},
			{"mac":"00:00:5e:00:53:04","name":"Attic","type":"uap","ip":"192.0.2.4","state":0}`,
	}, http.StatusNotFound)

	facts, err := p.Discover(t.Context())
	require.NoError(t, err)
	require.Len(t, facts, 4, "the public address of the gateway is left out")

	assert.Equal(t, "00:00:5e:00:53:02", factAt(t, facts, "192.0.2.1").Host.MAC)
	assert.Equal(t, "00:00:5e:00:53:01", factAt(t, facts, "198.51.100.1").Host.MAC)
	assert.Equal(t, "Gateway", factAt(t, facts, "198.51.100.1").Host.Hostname())
	assert.True(t, factAt(t, facts, "192.0.2.3").Present)
	assert.False(t, factAt(t, facts, "192.0.2.4").Present, "a device out of contact is only a record")
}

func TestUniFiNetworks(t *testing.T) {
	t.Parallel()

	p := testUniFi(t, map[string]string{"rest/networkconf": `
		{"name":"IoT","purpose":"corporate","ip_subnet":"198.51.100.1/25","vlan":30,"enabled":true},
		{"name":"Default","purpose":"corporate","ip_subnet":"192.0.2.1/24","vlan":""},
		{"name":"Guest","purpose":"guest","ip_subnet":"198.51.100.129/25","vlan":"40"},
		{"name":"Copy","purpose":"corporate","ip_subnet":"192.0.2.254/24","vlan":50,"enabled":false},
		{"name":"WAN","purpose":"wan","ip_subnet":"203.0.113.5/24"},
		{"name":"VPN","purpose":"remote-user-vpn","ip_subnet":"203.0.113.129/25"},
		{"name":"Tagged","purpose":"vlan-only","vlan":60}`}, http.StatusNotFound)

	got, err := p.Networks(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []Network{
		{Prefix: netip.MustParsePrefix("192.0.2.0/24"), Name: "Default"},
		{Prefix: netip.MustParsePrefix("198.51.100.128/25"), Name: "Guest", VLAN: 40},
		{Prefix: netip.MustParsePrefix("198.51.100.0/25"), Name: "IoT", VLAN: 30},
	}, got)
}

// A source that could not read every table returns no facts. Otherwise, the
// devices of the missing table would look like they left.
func TestUniFiDiscoverFailsAsAWhole(t *testing.T) {
	t.Parallel()

	client := `{"mac":"00:00:5e:00:53:10","ip":"192.0.2.10"}`

	facts, err := testUniFi(t, map[string]string{"stat/sta": client}, http.StatusForbidden).Discover(t.Context())
	require.ErrorIs(t, err, ErrAuth)
	assert.Nil(t, facts)

	_, err = testUniFi(t, nil, http.StatusNotFound).Networks(t.Context())
	require.ErrorIs(t, err, unifi.ErrNotFound)
	require.NotErrorIs(t, err, ErrAuth)
	require.NotErrorIs(t, err, ErrUnreachable)
}
