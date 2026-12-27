package scanner

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// neighEntry is the content of one RTM_NEWNEIGH message.
type neighEntry struct {
	family uint8
	state  uint16
	typ    uint8
	dst    []byte
	mac    []byte
}

// message encodes e as the kernel does in the reply to a dump.
func (e neighEntry) message() []byte {
	body := make([]byte, unix.SizeofNdMsg)
	body[0] = e.family
	binary.NativeEndian.PutUint16(body[8:], e.state)
	body[11] = e.typ

	for _, attr := range []struct {
		kind  uint16
		value []byte
	}{
		{kind: unix.NDA_DST, value: e.dst},
		{kind: unix.NDA_LLADDR, value: e.mac},
	} {
		if attr.value == nil {
			continue
		}

		size := uint16(unix.SizeofRtAttr + len(attr.value)) //nolint:gosec // A test attribute is a few bytes long.
		body = binary.NativeEndian.AppendUint16(body, size)
		body = binary.NativeEndian.AppendUint16(body, attr.kind)
		body = append(body, attr.value...)

		for len(body)%attrAlign != 0 {
			body = append(body, 0)
		}
	}

	return netlinkMessage(unix.RTM_NEWNEIGH, body)
}

func netlinkMessage(kind uint16, body []byte) []byte {
	b := make([]byte, unix.SizeofNlMsghdr, unix.SizeofNlMsghdr+len(body))
	binary.NativeEndian.PutUint32(b, uint32(unix.SizeofNlMsghdr+len(body))) //nolint:gosec // A test message is a few bytes long.
	binary.NativeEndian.PutUint16(b[4:], kind)

	return append(b, body...)
}

func TestParseNeighbours(t *testing.T) {
	t.Parallel()

	mac := []byte{0x00, 0x00, 0x5e, 0x00, 0x53, 0x01}

	var rib []byte

	for _, e := range []neighEntry{
		{family: unix.AF_INET, state: unix.NUD_REACHABLE, typ: unix.RTN_UNICAST, dst: []byte{192, 0, 2, 1}, mac: mac},
		{family: unix.AF_INET, state: unix.NUD_INCOMPLETE, typ: unix.RTN_UNICAST, dst: []byte{192, 0, 2, 2}},
		{family: unix.AF_INET, state: unix.NUD_REACHABLE, typ: unix.RTN_MULTICAST, dst: []byte{224, 0, 0, 251}, mac: mac},
		{family: unix.AF_INET6, state: unix.NUD_REACHABLE, typ: unix.RTN_UNICAST, dst: make([]byte, 16), mac: mac},
		{family: unix.AF_INET, state: unix.NUD_REACHABLE, typ: unix.RTN_UNICAST, mac: mac},
	} {
		rib = append(rib, e.message()...)
	}

	rib = append(rib, netlinkMessage(unix.NLMSG_DONE, make([]byte, 4))...)

	got, err := parseNeighbours(rib)
	require.NoError(t, err)

	assert.Equal(t, []neighbour{
		{addr: netip.MustParseAddr("192.0.2.1"), mac: "00:00:5e:00:53:01", state: neighConfirmed},
		{addr: netip.MustParseAddr("192.0.2.2"), state: neighResolving},
	}, got, "only unicast IPv4 entries with an address belong in the table")
}

func TestParseNeighbourRejectsBadAttributeSizes(t *testing.T) {
	t.Parallel()

	for name, size := range map[string]uint16{"shorter than its header": 2, "longer than the message": 200} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			body := make([]byte, unix.SizeofNdMsg)
			body[0], body[11] = unix.AF_INET, unix.RTN_UNICAST
			body = binary.NativeEndian.AppendUint16(body, size)
			body = binary.NativeEndian.AppendUint16(body, unix.NDA_DST)
			body = append(body, 192, 0, 2, 1)

			_, ok := parseNeighbour(body)
			assert.False(t, ok)
		})
	}

	_, ok := parseNeighbour(nil)
	assert.False(t, ok)
}

// TestNeighbourState holds the rule that makes MethodARP trustworthy: only an
// address that answered now is proof of a host.
func TestNeighbourState(t *testing.T) {
	t.Parallel()

	for nud, want := range map[uint16]neighState{
		unix.NUD_REACHABLE:  neighConfirmed,
		unix.NUD_INCOMPLETE: neighResolving,
		unix.NUD_DELAY:      neighVerifying,
		unix.NUD_PROBE:      neighVerifying,
		unix.NUD_STALE:      neighUnproven,
		unix.NUD_FAILED:     neighFailed,
		unix.NUD_NOARP:      neighUnproven,
		unix.NUD_PERMANENT:  neighUnproven,
		unix.NUD_NONE:       neighUnproven,
	} {
		assert.Equal(t, want, neighbourState(nud), "state %#x", nud)
	}
}

// TestReadNeighboursNeedsNoPrivileges reads the table of the machine that runs
// the tests. Its content is unknown, so only the read itself is checked.
func TestReadNeighboursNeedsNoPrivileges(t *testing.T) {
	t.Parallel()

	_, err := readNeighbours()
	require.NoError(t, err)
}
