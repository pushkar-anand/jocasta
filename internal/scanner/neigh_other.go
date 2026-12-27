//go:build !linux

package scanner

// arpSupported reports whether MethodARP works on this system.
const arpSupported = false

// readNeighbours always fails here. Only Linux gives the state of each entry
// without privileges.
func readNeighbours() ([]neighbour, error) {
	return nil, ErrARPUnsupported
}
