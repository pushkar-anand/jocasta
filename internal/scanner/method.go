package scanner

import (
	"errors"
	"fmt"
)

// Method is what a sweep accepts as proof that a host is up.
type Method string

const (
	// MethodICMP counts the hosts that answer an ICMP echo request.
	MethodICMP Method = "icmp"

	// MethodARP counts the same hosts, and also the hosts that answer ARP but
	// not the echo request. An example is a host whose firewall drops ping. It
	// works only on Linux, and only for networks that this host is on.
	MethodARP Method = "arp"
)

// ErrUnknownMethod is returned for a method name that is not a Method.
var ErrUnknownMethod = errors.New("unknown scan method")

// ErrARPUnsupported is returned for MethodARP on a system where the scanner
// cannot read the state of the neighbour table.
var ErrARPUnsupported = errors.New("the arp scan method works only on Linux; use icmp on this system")

// ParseMethod returns the Method that name gives. It returns ErrUnknownMethod
// for any other name, and ErrARPUnsupported for a method that this system
// cannot run.
func ParseMethod(name string) (Method, error) {
	switch m := Method(name); m {
	case MethodICMP:
		return m, nil
	case MethodARP:
		if !arpSupported {
			return "", ErrARPUnsupported
		}

		return m, nil
	default:
		return "", fmt.Errorf("%w %q; use %s or %s", ErrUnknownMethod, name, MethodICMP, MethodARP)
	}
}
