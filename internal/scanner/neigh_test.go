package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	hostA = netip.MustParseAddr("192.0.2.1")
	hostB = netip.MustParseAddr("192.0.2.2")
	hostC = netip.MustParseAddr("192.0.2.3")
)

const (
	macA = "00:00:5e:00:53:01"
	macB = "00:00:5e:00:53:02"
)

func noReply(netip.Addr) bool { return false }

// script returns a table reader that gives each table in turn, and then
// repeats the last one.
func script(tables ...[]neighbour) func() ([]neighbour, error) {
	return func() ([]neighbour, error) {
		table := tables[0]
		if len(tables) > 1 {
			tables = tables[1:]
		}

		return table, nil
	}
}

func TestARPWatchKeepsOnlyConfirmedTargets(t *testing.T) {
	t.Parallel()

	other := netip.MustParseAddr("198.51.100.1")
	w := newARPWatch(script(
		[]neighbour{
			{addr: hostA, mac: macA, state: neighConfirmed},
			{addr: hostB, mac: macB, state: neighUnproven},
			{addr: hostC, state: neighConfirmed},
			{addr: other, mac: macB, state: neighConfirmed},
		},
		nil,
	), []netip.Addr{hostA, hostB, hostC})

	require.NoError(t, w.poll())
	require.NoError(t, w.poll())

	assert.Equal(t, map[netip.Addr]string{hostA: macA}, w.take(),
		"an address stays confirmed after the kernel deletes its entry")
}

func TestARPWatchRetryUseless(t *testing.T) {
	t.Parallel()

	silent := netip.MustParseAddr("192.0.2.4")
	w := newARPWatch(script([]neighbour{
		{addr: hostA, state: neighResolving},
		{addr: hostB, mac: macB, state: neighVerifying},
		{addr: hostC, state: neighFailed},
	}), []netip.Addr{hostA, hostB, hostC, silent})

	require.NoError(t, w.poll())

	assert.True(t, w.retryUseless(hostA))
	assert.True(t, w.retryUseless(hostC))
	assert.False(t, w.retryUseless(hostB), "the kernel sends to an old hardware address at once, so a retry is useful")
	assert.False(t, w.retryUseless(silent), "an address with no entry was not asked for")
}

func TestARPWatchSettle(t *testing.T) {
	t.Parallel()

	verifying := []neighbour{{addr: hostA, mac: macA, state: neighVerifying}}
	confirmed := []neighbour{{addr: hostA, mac: macA, state: neighConfirmed}}

	const (
		wait  = 2 * time.Second
		limit = 10 * time.Second
	)

	tests := map[string]struct {
		read     func() ([]neighbour, error)
		answered func(netip.Addr) bool
		want     time.Duration
		found    int
	}{
		"nothing pending waits only for echo replies": {
			read: script(nil), answered: noReply, want: wait,
		},
		"a pending address holds the sweep until the kernel decides": {
			read:     script(append(slices.Repeat([][]neighbour{verifying}, 20), confirmed)...),
			answered: noReply, want: 5 * time.Second, found: 1,
		},
		"an address that never settles stops at the limit": {
			read: script(verifying), answered: noReply, want: limit,
		},
		"an address with an echo reply is not waited for": {
			read: script(verifying), answered: func(netip.Addr) bool { return true }, want: wait,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				w := newARPWatch(tt.read, []netip.Addr{hostA})
				start := time.Now()

				require.NoError(t, w.settle(t.Context(), wait, limit, tt.answered))
				assert.Equal(t, tt.want, time.Since(start))
				assert.Len(t, w.take(), tt.found)
			})
		})
	}
}

func TestARPWatchStops(t *testing.T) {
	t.Parallel()

	errRead := errors.New("no table")
	broken := newARPWatch(func() ([]neighbour, error) { return nil, errRead }, []netip.Addr{hostA})

	require.ErrorIs(t, broken.settle(t.Context(), 0, 0, noReply), errRead)
	require.ErrorIs(t, broken.watch(t.Context()), errRead)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	idle := newARPWatch(script(nil), []netip.Addr{hostA})
	require.ErrorIs(t, idle.settle(ctx, time.Hour, time.Hour, noReply), context.Canceled)
	require.NoError(t, idle.watch(ctx))
}

func TestDropProxied(t *testing.T) {
	t.Parallel()

	confirmed := make(map[netip.Addr]string)
	addr := netip.MustParseAddr("192.0.2.100")

	for range maxARPOnlyPerMAC + 1 {
		confirmed[addr] = macA
		addr = addr.Next()
	}

	addr = netip.MustParseAddr("192.0.2.200")

	for range maxARPOnlyPerMAC {
		confirmed[addr] = macB
		addr = addr.Next()
	}

	confirmed[hostA] = macA
	replies := map[netip.Addr]time.Duration{hostA: time.Millisecond}

	dropped := dropProxied(confirmed, replies)

	assert.Equal(t, map[string]int{macA: maxARPOnlyPerMAC + 1}, dropped)
	assert.Len(t, confirmed, maxARPOnlyPerMAC+1)
	assert.Equal(t, macA, confirmed[hostA], "an address with an echo reply is a real host")
}

func TestSplitOnLink(t *testing.T) {
	t.Parallel()

	far := netip.MustParseAddr("198.51.100.1")

	near, routed := splitOnLink(
		slices.Values([]netip.Addr{hostA, far, hostB}),
		[]netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
	)

	assert.Equal(t, []netip.Addr{hostA, hostB}, near)
	assert.Equal(t, []netip.Addr{far}, routed)
}

// TestEnrichJoinsEchoAndARP covers a host that sent an echo reply, one that
// answered both, and one that answered only ARP.
func TestEnrichJoinsEchoAndARP(t *testing.T) {
	t.Parallel()

	s := New(slog.New(slog.DiscardHandler),
		WithNameResolution(false),
		WithMDNSResolution(false),
		WithNetBIOSResolution(false),
		WithDNSSDResolution(false),
		WithSSDPResolution(false),
	)

	found := s.enrich(t.Context(),
		map[netip.Addr]time.Duration{hostA: time.Millisecond, hostB: 2 * time.Millisecond},
		map[netip.Addr]string{hostB: macA, hostC: macB},
		time.Now(),
	)
	require.Len(t, found, 3)

	assert.Equal(t, hostA, found[0].Address())
	assert.False(t, found[0].ARPOnly)

	assert.Equal(t, hostB, found[1].Address())
	assert.False(t, found[1].ARPOnly)
	assert.Equal(t, 2*time.Millisecond, found[1].RTT)
	assert.Equal(t, macA, found[1].MAC)

	assert.Equal(t, hostC, found[2].Address())
	assert.True(t, found[2].ARPOnly)
	assert.Equal(t, macB, found[2].MAC)

	b, err := json.Marshal(found[2])
	require.NoError(t, err)
	assert.NotContains(t, string(b), `"rtt"`, "a host with no echo reply has no response time")
	assert.Contains(t, string(b), `"arp_only":true`)

	b, err = json.Marshal(found[1])
	require.NoError(t, err)
	assert.Contains(t, string(b), `"rtt":2000000`)
	assert.NotContains(t, string(b), "arp_only")
}

func TestParseMethod(t *testing.T) {
	t.Parallel()

	m, err := ParseMethod("icmp")
	require.NoError(t, err)
	assert.Equal(t, MethodICMP, m)

	m, err = ParseMethod("arp")
	if arpSupported {
		require.NoError(t, err)
		assert.Equal(t, MethodARP, m)
	} else {
		require.ErrorIs(t, err, ErrARPUnsupported)
	}

	for _, name := range []string{"", "ARP", "tcp"} {
		_, err = ParseMethod(name)
		require.ErrorIs(t, err, ErrUnknownMethod)
	}
}
