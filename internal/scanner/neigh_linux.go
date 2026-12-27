package scanner

import (
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/pushkar-anand/jocasta/internal/hosts"
)

// arpSupported reports whether MethodARP works on this system.
const arpSupported = true

// attrAlign is the boundary on which each netlink attribute starts.
const attrAlign = 4

// readNeighbours returns the IPv4 neighbour table with the state of each
// entry. It asks over netlink, because /proc/net/arp does not give the state.
// The read needs no privileges.
func readNeighbours() ([]neighbour, error) {
	rib, err := syscall.NetlinkRIB(unix.RTM_GETNEIGH, unix.AF_INET)
	if err != nil {
		return nil, fmt.Errorf("read neighbour table over netlink: %w", err)
	}

	return parseNeighbours(rib)
}

// parseNeighbours reads the reply to an RTM_GETNEIGH dump. It skips each entry
// that has no unicast IPv4 address.
func parseNeighbours(rib []byte) ([]neighbour, error) {
	msgs, err := syscall.ParseNetlinkMessage(rib)
	if err != nil {
		return nil, fmt.Errorf("parse neighbour table: %w", err)
	}

	var out []neighbour

	for _, m := range msgs {
		if m.Header.Type != unix.RTM_NEWNEIGH {
			continue
		}

		if n, ok := parseNeighbour(m.Data); ok {
			out = append(out, n)
		}
	}

	return out, nil
}

// parseNeighbour reads one entry: a struct ndmsg, then its attributes.
func parseNeighbour(b []byte) (neighbour, bool) {
	// The offsets are those of struct ndmsg: the family is at 0, the state at
	// 8 and the type at 11.
	if len(b) < unix.SizeofNdMsg || b[0] != unix.AF_INET || b[11] != unix.RTN_UNICAST {
		return neighbour{}, false
	}

	n := neighbour{state: neighbourState(binary.NativeEndian.Uint16(b[8:10]))}

	for attrs := b[unix.SizeofNdMsg:]; len(attrs) >= unix.SizeofRtAttr; {
		size := int(binary.NativeEndian.Uint16(attrs[0:2]))
		if size < unix.SizeofRtAttr || size > len(attrs) {
			return neighbour{}, false
		}

		value := attrs[unix.SizeofRtAttr:size]

		switch binary.NativeEndian.Uint16(attrs[2:4]) {
		case unix.NDA_DST:
			n.addr, _ = netip.AddrFromSlice(value)
		case unix.NDA_LLADDR:
			n.mac, _ = hosts.CanonicalMAC(net.HardwareAddr(value).String())
		}

		attrs = attrs[min((size+attrAlign-1)&^(attrAlign-1), len(attrs)):]
	}

	return n, n.addr.Is4()
}

// neighbourState maps a NUD_* state of the kernel to what it tells a sweep.
func neighbourState(nud uint16) neighState {
	switch nud {
	case unix.NUD_REACHABLE:
		return neighConfirmed
	case unix.NUD_INCOMPLETE:
		return neighResolving
	case unix.NUD_DELAY, unix.NUD_PROBE:
		return neighVerifying
	case unix.NUD_FAILED:
		return neighFailed
	default:
		return neighUnproven
	}
}
