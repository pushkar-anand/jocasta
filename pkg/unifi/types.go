package unifi

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Int is a number that the application renders as a JSON number, as a string,
// or as an empty string for no value.
type Int int

// UnmarshalJSON reads any of these forms. No value is zero.
func (i *Int) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*i = 0

		return nil
	}

	n, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("unifi: number %q: %w", s, err)
	}

	*i = Int(n)

	return nil
}

// Client is a device that is connected now, over a cable or Wi-Fi.
type Client struct {
	MAC string `json:"mac"`

	// IP is the current address. It is empty for a client that connected a
	// moment ago. The application also reports a last_ip. That address can
	// belong to a different device by now, so this package leaves it out.
	IP string `json:"ip"`

	// Name is the name that an administrator gave the client. Hostname is the
	// name that the client asked for. Each is often empty.
	Name     string `json:"name"`
	Hostname string `json:"hostname"`

	IsWired bool `json:"is_wired"`

	// SSID is the Wi-Fi network of a client that is not wired.
	SSID string `json:"essid"`
}

// Clients returns the clients that are connected now.
func (u *UniFi) Clients(ctx context.Context) ([]Client, error) {
	return u.list[Client](ctx, "stat/sta")
}

// Purposes of a network that has devices on it. Every other purpose is an
// uplink, a VPN, or a VLAN that a different router serves.
const (
	PurposeCorporate = "corporate"
	PurposeGuest     = "guest"
)

// Network is one configured network of the site.
type Network struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`

	// IPSubnet is the address of the gateway on the network, with the prefix
	// length, such as 192.0.2.1/24.
	IPSubnet string `json:"ip_subnet"`

	// VLAN is zero on the untagged network.
	VLAN Int `json:"vlan"`

	// Enabled is nil when the application does not tell.
	Enabled *bool `json:"enabled"`
}

// Local reports whether the network is on, and is one that devices connect
// to.
func (n Network) Local() bool {
	return (n.Enabled == nil || *n.Enabled) && localPurpose(n.Purpose)
}

// Networks returns every configured network, also uplinks and VPNs.
func (u *UniFi) Networks(ctx context.Context) ([]Network, error) {
	return u.list[Network](ctx, "rest/networkconf")
}

// stateConnected is the state of a device that the application is in contact
// with.
const stateConnected = 1

// Device is a gateway, switch or access point that the application manages.
type Device struct {
	MAC  string `json:"mac"`
	Name string `json:"name"`

	// Type is the family of the device, such as "udm", "usw" or "uap".
	Type string `json:"type"`

	// IP is the management address. On a gateway, it can be the public
	// address of the uplink.
	IP string `json:"ip"`

	State Int `json:"state"`

	// Networks are the networks that a gateway serves. Other devices have
	// none.
	Networks []DeviceNetwork `json:"network_table"`
}

// DeviceNetwork is the interface of a gateway on one network.
type DeviceNetwork struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`

	// MAC is the hardware address of the interface. It can be empty.
	MAC string `json:"mac"`

	// IPSubnet is the address of the gateway with the prefix length.
	IPSubnet string `json:"ip_subnet"`
}

// Local reports whether the network is one that devices connect to.
func (n DeviceNetwork) Local() bool { return localPurpose(n.Purpose) }

// Connected reports whether the application is in contact with the device.
func (d Device) Connected() bool { return d.State == stateConnected }

// Gateway reports whether the device routes the networks of the site.
func (d Device) Gateway() bool {
	switch d.Type {
	case "ugw", "udm", "uxg":
		return true
	default:
		return len(d.Networks) > 0
	}
}

// Devices returns the devices that the application manages, connected or not.
func (u *UniFi) Devices(ctx context.Context) ([]Device, error) {
	return u.list[Device](ctx, "stat/device")
}

func localPurpose(p string) bool {
	return p == PurposeCorporate || p == PurposeGuest
}
