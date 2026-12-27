// Package unifi reads the state of a network from the UniFi Network
// Application.
//
// It reads the API that the web interface of the application uses. Ubiquiti
// also documents an integration API. That API gives one name for each client.
// It does not tell whether an administrator chose the name or the device
// asked for it. It also does not tell the network name (SSID) of a client,
// and it accepts only an API key, never a local user.
//
// The application runs on a UniFi OS console, or on a computer that hosts it
// alone. A console serves it under a path prefix, and has its own sign-in
// endpoint. The client finds out which of the two answers.
//
// The package only reads. It never writes. Addresses and hardware addresses
// stay strings, as the application renders them. So if a row has a malformed
// address, the caller loses only that row.
package unifi

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const (
	defaultPort    = 443
	defaultTimeout = 10 * time.Second

	// defaultSite is the internal name of the first site. The application
	// creates it, and most installations have no other.
	defaultSite = "default"

	// consolePrefix is where a UniFi OS console serves the application.
	consolePrefix = "/proxy/network"

	// maxBody limits the size of a response. A device entry can have a
	// hundred kilobytes of port and radio statistics, so this is more than
	// the other clients allow.
	maxBody = 32 << 20
)

type (
	// Config says which UniFi Network Application to read and how to reach
	// it.
	Config struct {
		// Host is the address or name of the console or server, without a
		// port.
		Host string

		// Port defaults to 443, the port of a UniFi OS console. An application
		// that runs without UniFi OS usually serves 8443.
		Port int

		// APIKey signs each request. If it is set, the client does not use
		// User and Password.
		APIKey string

		// User and Password are a local account of the application.
		User     string
		Password string

		// Site is the internal name of the site, as in the address of the web
		// interface. The default is "default".
		Site string

		// Insecure skips certificate verification. UniFi serves a self-signed
		// certificate, unless you install one.
		Insecure bool

		// Timeout limits each request on its own. The default is 10s. Only the
		// context of the caller limits a whole read.
		Timeout time.Duration
	}

	// UniFi is a read-only client for one site of one application. It is safe
	// for concurrent use.
	UniFi struct {
		cfg    Config
		client *http.Client
		base   *url.URL

		// mu guards session. Every read shares session until the application
		// refuses it.
		mu      sync.Mutex
		session *session
	}

	// session is what the client learned when it first reached the
	// application. The cookie of a sign-in is in the jar of the HTTP client.
	session struct {
		// prefix is the path before the endpoints of the application. It is
		// empty without UniFi OS.
		prefix string
	}
)

// A Config with one of these problems cannot work, so New refuses it.
var (
	// ErrNoHost is a config that names no application.
	ErrNoHost = errors.New("unifi: no host configured")

	// ErrNoCredentials is a config with neither an API key nor a user.
	ErrNoCredentials = errors.New("unifi: no api key or user configured")
)

// New builds a client for the application that cfg names.
//
// It does no I/O. So if the application is down at startup, the server still
// starts and tries again later.
func New(cfg *Config) (*UniFi, error) {
	if cfg == nil || cfg.Host == "" {
		return nil, ErrNoHost
	}

	if cfg.APIKey == "" && cfg.User == "" {
		return nil, ErrNoCredentials
	}

	c := *cfg
	c.Port = cmp.Or(c.Port, defaultPort)
	c.Site = cmp.Or(c.Site, defaultSite)

	if c.Timeout <= 0 {
		c.Timeout = defaultTimeout
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()

	if c.Insecure {
		// Clone copies the default TLS settings, but it can leave the TLS
		// config nil.
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{} //nolint:gosec // the next line is the point.
		}

		transport.TLSClientConfig.InsecureSkipVerify = true
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("cookie jar: %w", err)
	}

	return &UniFi{
		cfg: c,
		client: &http.Client{
			Transport: transport,
			Timeout:   c.Timeout,
			Jar:       jar,

			// A redirect tells which kind of server answers. No endpoint that
			// the client reads redirects. Without this, a redirect could also
			// take the API key to a different host.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		base: &url.URL{Scheme: "https", Host: net.JoinHostPort(c.Host, strconv.Itoa(c.Port))},
	}, nil
}

// Addr is the base URL that this client reads. Use it in a log line to name
// the application that answered.
func (u *UniFi) Addr() string { return u.base.String() }

// envelope wraps every answer of the application.
type envelope[T any] struct {
	Meta struct {
		Result  string `json:"rc"`
		Message string `json:"msg"`
	} `json:"meta"`
	Data []T `json:"data"`
}

// list reads a collection of the site.
//
// The application expires a session, and then answers 401. So list signs in
// one more time and tries again. It does not do this for a session that it
// just opened, or for an API key. There, a 401 means that the credentials do
// not work.
func (u *UniFi) list[T any](ctx context.Context, path string) ([]T, error) {
	s, fresh, err := u.open(ctx)
	if err != nil {
		return nil, err
	}

	rows, err := u.read[T](ctx, s, path)

	refusal, refused := errors.AsType[*Error](err)
	if !refused {
		return rows, err
	}

	// A server that starts up can look like the other kind. So after any
	// refusal, the next read finds out again.
	u.forget(s)

	if refusal.Status != http.StatusUnauthorized || fresh || u.cfg.APIKey != "" {
		return nil, err
	}

	if s, _, err = u.open(ctx); err != nil {
		return nil, err
	}

	return u.read[T](ctx, s, path)
}

// read sends one read in s and decodes the rows.
func (u *UniFi) read[T any](ctx context.Context, s *session, path string) ([]T, error) {
	target := u.base.JoinPath(s.prefix, "api", "s", url.PathEscape(u.cfg.Site), path)

	resp, err := u.send(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, statusError(path, resp)
	}

	var e envelope[T]

	// Clients choose their own hostnames. One that is not valid UTF-8 must not
	// lose the whole table.
	err = json.UnmarshalRead(io.LimitReader(resp.Body, maxBody), &e, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrUnexpected, path, err)
	}

	if e.Meta.Result != "ok" {
		return nil, &Error{Path: path, Status: resp.StatusCode, Message: e.Meta.Message}
	}

	return e.Data, nil
}

// open returns the session that reads share. If there is none, it finds out
// which kind of server answers, and signs in. fresh reports whether this call
// opened the session.
func (u *UniFi) open(ctx context.Context) (s *session, fresh bool, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.session != nil {
		return u.session, false, nil
	}

	console, err := u.isConsole(ctx)
	if err != nil {
		return nil, false, err
	}

	s = &session{}
	login := "/api/login"

	if console {
		s.prefix = consolePrefix
		login = "/api/auth/login"
	}

	if u.cfg.APIKey == "" {
		if err := u.login(ctx, login); err != nil {
			return nil, false, err
		}
	}

	u.session = s

	return s, true, nil
}

// forget removes s, unless another read already replaced it.
func (u *UniFi) forget(s *session) {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.session == s {
		u.session = nil
	}
}

// isConsole reports whether a UniFi OS console answers. A console serves its
// own page at the root. The application alone redirects the root to its
// interface.
func (u *UniFi) isConsole(ctx context.Context) (bool, error) {
	resp, err := u.send(ctx, http.MethodGet, u.base.JoinPath("/"), nil)
	if err != nil {
		return false, err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= http.StatusInternalServerError {
		return false, statusError("/", resp)
	}

	return resp.StatusCode == http.StatusOK, nil
}

// login signs in at path. The jar of the HTTP client keeps the cookie.
func (u *UniFi) login(ctx context.Context, path string) error {
	body, err := json.Marshal(map[string]string{
		"username": u.cfg.User,
		"password": u.cfg.Password,
	})
	if err != nil {
		return fmt.Errorf("request encode: %w", err)
	}

	resp, err := u.send(ctx, http.MethodPost, u.base.JoinPath(path), body)
	if err != nil {
		return err
	}

	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusBadRequest:
		// The application without UniFi OS answers 400 to a wrong password.
		return fmt.Errorf("%w: %w", ErrUnauthorized, statusError(path, resp))
	default:
		return statusError(path, resp)
	}
}

// send makes one request. The caller closes the body of the response.
//
// If send cannot reach the server at all, it returns [ErrUnreachable]. If the
// certificate does not verify, it returns [ErrTLS].
func (u *UniFi) send(ctx context.Context, method string, target *url.URL, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("request create: %w", err)
	}

	req.Header.Set("Accept", "application/json")

	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	if u.cfg.APIKey != "" {
		req.Header.Set("X-API-KEY", u.cfg.APIKey) //nolint:canonicalheader // the spelling that UniFi documents.
	}

	resp, err := u.client.Do(req)
	if err != nil {
		// A cancelled context means that the caller stopped. If the client
		// called it unreachable, the poller would try again during a shutdown.
		if ctx.Err() != nil {
			return nil, fmt.Errorf("request send: %w", err)
		}

		if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
			return nil, fmt.Errorf("%w: %w", ErrTLS, err)
		}

		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}

	return resp, nil
}
