package unifi

import (
	"context"
	"encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testKey      = "test-key"
	testUser     = "jocasta"
	testPassword = "test-password"

	clientsAnswer = `{"meta":{"rc":"ok"},"data":[
		{"mac":"00:00:5e:00:53:10","ip":"192.0.2.10","name":"Desk","hostname":"host-a","is_wired":true,"vlan":0},
		{"mac":"00:00:5e:00:53:11","hostname":"host-b","is_wired":false,"essid":"example","last_ip":"192.0.2.99"}
	]}`
)

// fakeUniFi serves the application as a console or alone. It accepts either
// the test key or a session from a sign-in.
type fakeUniFi struct {
	console bool

	// answers holds the body for each endpoint, under the site default.
	answers map[string]string

	mu       sync.Mutex
	sessions int
	valid    string
	paths    []string
}

func (f *fakeUniFi) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.paths = append(f.paths, r.Method+" "+r.URL.Path)

	prefix, login, cookie, refused := "", "/api/login", "unifises", http.StatusBadRequest
	if f.console {
		prefix, login, cookie, refused = "/proxy/network", "/api/auth/login", "TOKEN", http.StatusUnauthorized
	}

	switch r.URL.Path {
	case "/":
		if !f.console {
			http.Redirect(w, r, "/manage", http.StatusFound)
		}

		return
	case login:
		var in struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}

		if err := json.UnmarshalRead(r.Body, &in); err != nil || in.Username != testUser || in.Password != testPassword {
			refuse(w, refused, "api.err.Invalid")

			return
		}

		f.sessions++
		f.valid = strconv.Itoa(f.sessions)
		http.SetCookie(w, &http.Cookie{Name: cookie, Value: f.valid, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})

		return
	}

	c, err := r.Cookie(cookie)
	if r.Header.Get("X-Api-Key") != testKey && (err != nil || c.Value != f.valid) {
		refuse(w, http.StatusUnauthorized, "api.err.LoginRequired")

		return
	}

	for path, body := range f.answers {
		if r.URL.Path == prefix+"/api/s/default/"+path {
			_, _ = w.Write([]byte(body))

			return
		}
	}

	refuse(w, http.StatusBadRequest, noSite)
}

// expire ends the current session, as the application does after a while.
func (f *fakeUniFi) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.valid = "expired"
}

// seen returns the requests since the last call.
func (f *fakeUniFi) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := f.paths
	f.paths = nil

	return out
}

func refuse(w http.ResponseWriter, status int, msg string) {
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"meta":{"rc":"error","msg":"` + msg + `"},"data":[]}`))
}

// clientFor builds a client for h, served over TLS with a self-signed
// certificate.
func clientFor(t *testing.T, h http.Handler, cfg Config) *UniFi {
	t.Helper()

	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	host, port, err := net.SplitHostPort(u.Host)
	require.NoError(t, err)

	cfg.Host = host
	cfg.Port, err = strconv.Atoi(port)
	require.NoError(t, err)

	c, err := New(&cfg)
	require.NoError(t, err)

	return c
}

func TestNewRefusesAConfigThatCannotWork(t *testing.T) {
	t.Parallel()

	_, err := New(nil)
	require.ErrorIs(t, err, ErrNoHost)

	_, err = New(&Config{APIKey: testKey})
	require.ErrorIs(t, err, ErrNoHost)

	_, err = New(&Config{Host: "192.0.2.1"})
	require.ErrorIs(t, err, ErrNoCredentials)
}

func TestNewDefaultsToTheConsolePort(t *testing.T) {
	t.Parallel()

	u, err := New(&Config{Host: "192.0.2.1", APIKey: testKey})
	require.NoError(t, err)
	assert.Equal(t, "https://192.0.2.1:443", u.Addr())
}

func TestClientsReadsEitherKindOfServer(t *testing.T) {
	t.Parallel()

	key := Config{APIKey: testKey, Insecure: true}
	login := Config{User: testUser, Password: testPassword, Insecure: true}

	tests := []struct {
		name    string
		console bool
		cfg     Config
		want    []string
	}{
		{"console with a key", true, key, []string{"GET /", "GET /proxy/network/api/s/default/stat/sta"}},
		{"console with a user", true, login, []string{"GET /", "POST /api/auth/login", "GET /proxy/network/api/s/default/stat/sta"}},
		{"application with a key", false, key, []string{"GET /", "GET /api/s/default/stat/sta"}},
		{"application with a user", false, login, []string{"GET /", "POST /api/login", "GET /api/s/default/stat/sta"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeUniFi{console: tt.console, answers: map[string]string{"stat/sta": clientsAnswer}}
			u := clientFor(t, f, tt.cfg)

			got, err := u.Clients(t.Context())
			require.NoError(t, err)
			assert.Equal(t, []Client{
				{MAC: "00:00:5e:00:53:10", IP: "192.0.2.10", Name: "Desk", Hostname: "host-a", IsWired: true},
				{MAC: "00:00:5e:00:53:11", Hostname: "host-b", SSID: "example"},
			}, got)
			assert.Equal(t, tt.want, f.seen())

			// The second read uses what the first one found out.
			_, err = u.Clients(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tt.want[len(tt.want)-1:], f.seen())
		})
	}
}

func TestAnExpiredSessionSignsInAgain(t *testing.T) {
	t.Parallel()

	f := &fakeUniFi{console: true, answers: map[string]string{"stat/sta": clientsAnswer}}
	u := clientFor(t, f, Config{User: testUser, Password: testPassword, Insecure: true})

	_, err := u.Clients(t.Context())
	require.NoError(t, err)

	f.expire()

	got, err := u.Clients(t.Context())
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

func TestRejectedCredentials(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		console bool
		cfg     Config
	}{
		{"key", true, Config{APIKey: "wrong", Insecure: true}},
		{"password on a console", true, Config{User: testUser, Password: "wrong", Insecure: true}},
		{"password on the application", false, Config{User: testUser, Password: "wrong", Insecure: true}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeUniFi{console: tt.console}
			_, err := clientFor(t, f, tt.cfg).Clients(t.Context())
			require.ErrorIs(t, err, ErrUnauthorized)
			assert.NotContains(t, err.Error(), "wrong")

			// One attempt. A second one could lock the account.
			assert.Len(t, f.seen(), 2)
		})
	}
}

func TestAnUnknownSiteIsNotFound(t *testing.T) {
	t.Parallel()

	f := &fakeUniFi{console: true, answers: map[string]string{"stat/sta": clientsAnswer}}
	_, err := clientFor(t, f, Config{APIKey: testKey, Site: "other", Insecure: true}).Clients(t.Context())
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorContains(t, err, noSite)
}

func TestAnUnverifiedCertificate(t *testing.T) {
	t.Parallel()

	_, err := clientFor(t, &fakeUniFi{console: true}, Config{APIKey: testKey}).Clients(t.Context())
	require.ErrorIs(t, err, ErrTLS)
}

func TestAnUnreachableServer(t *testing.T) {
	t.Parallel()

	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	addr, ok := l.Addr().(*net.TCPAddr)
	require.True(t, ok)
	require.NoError(t, l.Close())

	u, err := New(&Config{Host: "127.0.0.1", Port: addr.Port, APIKey: testKey})
	require.NoError(t, err)

	_, err = u.Clients(t.Context())
	require.ErrorIs(t, err, ErrUnreachable)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = u.Clients(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, ErrUnreachable)
}

func TestAnAnswerThatIsNotTheAPI(t *testing.T) {
	t.Parallel()

	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html></html>"))
	})

	_, err := clientFor(t, h, Config{APIKey: testKey, Insecure: true}).Clients(t.Context())
	require.ErrorIs(t, err, ErrUnexpected)
}

// A server that starts up answers an error. The client must not take it for
// the application without UniFi OS from then on.
func TestAServerThatStartsUpIsFoundLater(t *testing.T) {
	t.Parallel()

	f := &fakeUniFi{console: true, answers: map[string]string{"stat/sta": clientsAnswer}}

	var once sync.Once

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		starting := false

		once.Do(func() { starting = true })

		if starting {
			w.WriteHeader(http.StatusBadGateway)

			return
		}

		f.ServeHTTP(w, r)
	})

	u := clientFor(t, h, Config{APIKey: testKey, Insecure: true})

	_, err := u.Clients(t.Context())
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrUnauthorized)

	_, err = u.Clients(t.Context())
	require.NoError(t, err)
}

// The key must not follow a redirect to a different host.
func TestARedirectIsNotFollowed(t *testing.T) {
	t.Parallel()

	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the client followed a redirect")
	}))
	t.Cleanup(other.Close)

	h := http.RedirectHandler(other.URL, http.StatusFound)

	_, err := clientFor(t, h, Config{APIKey: testKey, Insecure: true}).Clients(t.Context())
	require.Error(t, err)
}

func TestAnInvalidHostnameKeepsTheTable(t *testing.T) {
	t.Parallel()

	f := &fakeUniFi{console: true, answers: map[string]string{
		"stat/sta": `{"meta":{"rc":"ok"},"data":[{"mac":"00:00:5e:00:53:10","hostname":"host` + "\xff" + `"},{"mac":"00:00:5e:00:53:11"}]}`,
	}}

	got, err := clientFor(t, f, Config{APIKey: testKey, Insecure: true}).Clients(t.Context())
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

func TestNetworksReadsEveryFormOfVLAN(t *testing.T) {
	t.Parallel()

	f := &fakeUniFi{console: true, answers: map[string]string{"rest/networkconf": `{"meta":{"rc":"ok"},"data":[
		{"name":"Default","purpose":"corporate","ip_subnet":"192.0.2.1/24","vlan":"","enabled":true},
		{"name":"IoT","purpose":"corporate","ip_subnet":"198.51.100.1/25","vlan":30},
		{"name":"Guest","purpose":"guest","ip_subnet":"198.51.100.129/25","vlan":"40","enabled":true},
		{"name":"Off","purpose":"corporate","ip_subnet":"203.0.113.1/25","vlan":null,"enabled":false},
		{"name":"WAN","purpose":"wan","enabled":true}
	]}`}}

	got, err := clientFor(t, f, Config{APIKey: testKey, Insecure: true}).Networks(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 5)

	vlans := make([]Int, len(got))
	local := make([]bool, len(got))

	for i, n := range got {
		vlans[i] = n.VLAN
		local[i] = n.Local()
	}

	assert.Equal(t, []Int{0, 30, 40, 0, 0}, vlans)
	assert.Equal(t, []bool{true, true, true, false, false}, local)
}

func TestIntRefusesText(t *testing.T) {
	t.Parallel()

	var i Int
	require.Error(t, i.UnmarshalJSON([]byte(`"ten"`)))
}

func TestDevices(t *testing.T) {
	t.Parallel()

	f := &fakeUniFi{console: true, answers: map[string]string{"stat/device": `{"meta":{"rc":"ok"},"data":[
		{"mac":"00:00:5e:00:53:01","name":"Gateway","type":"udm","ip":"203.0.113.5","state":1,
		 "network_table":[{"name":"Default","purpose":"corporate","mac":"00:00:5e:00:53:02","ip_subnet":"192.0.2.1/24"}]},
		{"mac":"00:00:5e:00:53:03","name":"Attic","type":"uap","ip":"192.0.2.3","state":0}
	]}`}}

	got, err := clientFor(t, f, Config{APIKey: testKey, Insecure: true}).Devices(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 2)

	assert.True(t, got[0].Gateway())
	assert.True(t, got[0].Connected())
	assert.True(t, got[0].Networks[0].Local())
	assert.False(t, got[1].Gateway())
	assert.False(t, got[1].Connected())
}
