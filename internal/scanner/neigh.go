package scanner

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"sync"
	"time"
)

const (
	// arpBatch is how many on-link addresses one batch of an ARP sweep probes.
	// The kernel keeps an entry for each address, with a default limit of
	// 1024 for the whole machine. Above 512, it starts to delete entries.
	arpBatch = 256

	// arpPoll is the time between two reads of the neighbour table.
	arpPoll = 250 * time.Millisecond

	// arpSettle is the longest wait for the kernel to decide on each address
	// after the last probe. With the default settings of the kernel, an old
	// entry stays unchecked for 5 seconds. Then the kernel asks three times,
	// one second apart. The rest is a margin.
	arpSettle = 10 * time.Second

	// maxARPOnlyPerMAC is how many addresses can share a hardware address when
	// ARP is the only proof of them. A router with proxy ARP answers for every
	// address that it can route to, used or not. A host with a few extra
	// addresses stays below the limit.
	maxARPOnlyPerMAC = 8
)

// neighState is what an entry of the neighbour table tells a sweep.
type neighState int

const (
	// neighUnproven is an entry that is no proof of a host. Its last answer is
	// old, or an operator set the entry.
	neighUnproven neighState = iota

	// neighFailed is an address that did not answer. The kernel asked for it
	// more than once.
	neighFailed

	// neighResolving is an address with no known hardware address, that the
	// kernel asks for now.
	neighResolving

	// neighVerifying is an old entry that the kernel checks again.
	neighVerifying

	// neighConfirmed is an address that answered. The kernel keeps this state
	// for 15 to 45 seconds after the answer. So a host that left less than
	// that before the sweep can still be here.
	neighConfirmed
)

// neighbour is one entry of the neighbour table. The hardware address is empty
// when the kernel does not know it.
type neighbour struct {
	addr  netip.Addr
	mac   string
	state neighState
}

// arpWatch collects the addresses of one batch that the kernel confirms over
// ARP. It reads the table again and again, because an entry can expire, or be
// deleted, before the batch ends.
type arpWatch struct {
	read    func() ([]neighbour, error)
	targets map[netip.Addr]struct{}

	mu        sync.Mutex
	confirmed map[netip.Addr]string

	// last has the state of each target at the last poll. A target with no
	// entry in the table is not in it.
	last map[netip.Addr]neighState
}

func newARPWatch(read func() ([]neighbour, error), targets []netip.Addr) *arpWatch {
	w := &arpWatch{
		read:      read,
		targets:   make(map[netip.Addr]struct{}, len(targets)),
		confirmed: make(map[netip.Addr]string),
	}

	for _, addr := range targets {
		w.targets[addr] = struct{}{}
	}

	return w
}

// poll reads the table once.
func (w *arpWatch) poll() error {
	table, err := w.read()
	if err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	w.last = make(map[netip.Addr]neighState, len(w.targets))

	for _, n := range table {
		if _, ok := w.targets[n.addr]; !ok {
			continue
		}

		w.last[n.addr] = n.state

		// An interface without ARP can give an entry with no hardware address.
		// It proves nothing.
		if n.state == neighConfirmed && n.mac != "" {
			w.confirmed[n.addr] = n.mac
		}
	}

	return nil
}

// retryUseless reports whether a second echo request to addr can find nothing
// new, as of the last poll. While the kernel asks for an address, it holds the
// first request, and sends it when the host answers. After the kernel gave up,
// a second request makes it ask again from the start. In both cases the held
// requests fill the send buffer of the socket, and the sweep stops until the
// kernel drops them.
func (w *arpWatch) retryUseless(addr netip.Addr) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	state := w.last[addr]

	return state == neighResolving || state == neighFailed
}

// undecided reports whether the last poll found an address that the kernel did
// not decide on yet, and that is not known to be up.
func (w *arpWatch) undecided(answered func(netip.Addr) bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	for addr, state := range w.last {
		if state != neighResolving && state != neighVerifying {
			continue
		}

		if _, ok := w.confirmed[addr]; !ok && !answered(addr) {
			return true
		}
	}

	return false
}

// take returns a copy of the confirmed addresses, with their hardware
// addresses.
func (w *arpWatch) take() map[netip.Addr]string {
	w.mu.Lock()
	defer w.mu.Unlock()

	return maps.Clone(w.confirmed)
}

// watch polls the table until ctx is cancelled. It returns the first read
// error.
func (w *arpWatch) watch(ctx context.Context) error {
	ticker := time.NewTicker(arpPoll)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}

		if err := w.poll(); err != nil {
			return fmt.Errorf("watch neighbour table: %w", err)
		}
	}
}

// settle polls until the kernel has decided on every address, for at least
// wait. It gives up at limit, or at wait if that is longer.
func (w *arpWatch) settle(ctx context.Context, wait, limit time.Duration, answered func(netip.Addr) bool) error {
	start := time.Now()

	ticker := time.NewTicker(arpPoll)
	defer ticker.Stop()

	for {
		if err := w.poll(); err != nil {
			return fmt.Errorf("watch neighbour table: %w", err)
		}

		elapsed := time.Since(start)
		if elapsed >= wait && (elapsed >= limit || !w.undecided(answered)) {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// dropProxied removes from confirmed the addresses that only a proxy answers
// for: those with no echo reply, whose hardware address answers for more than
// maxARPOnlyPerMAC of them. It returns how many it removed for each hardware
// address.
func dropProxied(confirmed map[netip.Addr]string, answered map[netip.Addr]time.Duration) map[string]int {
	dropped := make(map[string]int)

	for addr, mac := range confirmed {
		if _, ok := answered[addr]; !ok {
			dropped[mac]++
		}
	}

	maps.DeleteFunc(dropped, func(_ string, n int) bool { return n <= maxARPOnlyPerMAC })

	maps.DeleteFunc(confirmed, func(addr netip.Addr, mac string) bool {
		_, ok := answered[addr]

		return !ok && dropped[mac] > 0
	})

	return dropped
}
