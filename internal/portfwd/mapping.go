package portfwd

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// ProtocolTCP is the protocol of a mapping. It is the only protocol that
// Sandpit supports.
const ProtocolTCP = "tcp"

// MaxMappings is the largest number of mappings of one sandbox. The
// Registry and the Forwarder both apply it.
const MaxMappings = 32

// localhost is the only host name that the parsers of a host address
// accept. It is always 127.0.0.1: the daemon does not ask the resolver of
// the host, so a mapping never listens on another address.
const localhost = "localhost"

// DefaultHostIP returns the host address of a mapping with no address:
// 127.0.0.1.
func DefaultHostIP() netip.Addr { return netip.AddrFrom4([4]byte{127, 0, 0, 1}) }

// Mapping forwards a TCP port of the host to a TCP port of the guest. The
// daemon keeps the mappings of a sandbox in its state file. The JSON form
// is that record.
type Mapping struct {
	// HostIP is the host address of the listener. The zero value means
	// DefaultHostIP. 0.0.0.0 listens on all IPv4 addresses of the host. ::
	// listens on all IPv6 and IPv4 addresses of the host.
	HostIP netip.Addr `json:"host_ip"`
	// HostPort is the host port of the listener, from 1 to 65535.
	HostPort uint16 `json:"host_port"`
	// GuestPort is the TCP port in the guest, from 1 to 65535. The guest
	// agent connects to it on a loopback address of the guest.
	GuestPort uint16 `json:"guest_port"`
	// Protocol is ProtocolTCP. An empty value means ProtocolTCP.
	Protocol string `json:"protocol"`
	// CreatedAt is the time when the user published the mapping. The
	// Registry sets it when it is zero.
	CreatedAt time.Time `json:"created_at,omitzero"`
	// Auto tells that the daemon published the mapping itself, because a
	// program in the guest listens on the port (ports.auto_publish). The
	// daemon removes such a mapping when the program or the sandbox stops.
	Auto bool `json:"auto,omitempty"`
}

// ParseHostIP parses the host address of a mapping from the user. It
// accepts an IP address with no IPv6 zone, and localhost, which is
// 127.0.0.1. It accepts no other host name. An empty string gives
// DefaultHostIP. An IPv4-mapped IPv6 address gives the IPv4 address.
func ParseHostIP(s string) (netip.Addr, error) {
	if s == "" || strings.EqualFold(s, localhost) {
		return DefaultHostIP(), nil
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, errInvalid("Use an IP address or localhost, for example 127.0.0.1 or ::1. Do not put brackets around an IPv6 address.",
			"the host address %q is not an IP address", cleanText(s, 64))
	}
	m, err := Mapping{HostIP: ip, HostPort: 1, GuestPort: 1}.Validate()
	if err != nil {
		return netip.Addr{}, err
	}
	return m.HostIP, nil
}

// Validate checks m and returns it in its normal form:
//
//   - A zero HostIP becomes DefaultHostIP. An IPv4-mapped IPv6 address
//     becomes the IPv4 address.
//   - HostIP must have no IPv6 zone. It must not be a multicast address
//     or an IPv6 link-local address.
//   - HostPort and GuestPort must be from 1 to 65535. For a free host
//     port, select one with Registry.ReserveFree first.
//   - An empty Protocol becomes ProtocolTCP, and the case of Protocol
//     does not matter. UDP and all other protocols are not supported.
//
// The error wraps ErrInvalid. Validate keeps CreatedAt.
func (m Mapping) Validate() (Mapping, error) {
	if !m.HostIP.IsValid() {
		m.HostIP = DefaultHostIP()
	}
	if m.HostIP.Zone() != "" {
		return Mapping{}, errInvalid("Use an address with no zone, for example ::1.",
			"the host address %s has an IPv6 zone", cleanText(m.HostIP.String(), 128))
	}
	m.HostIP = m.HostIP.Unmap()
	switch {
	case m.HostIP.IsMulticast():
		return Mapping{}, errInvalid("Use a unicast address of this host, for example 127.0.0.1.",
			"the host address %s is a multicast address", m.HostIP)
	case m.HostIP.Is6() && m.HostIP.IsLinkLocalUnicast():
		return Mapping{}, errInvalid("Use another address of this host, for example ::1.",
			"the host address %s is an IPv6 link-local address, which needs a zone", m.HostIP)
	}
	switch p := strings.ToLower(m.Protocol); p {
	case "", ProtocolTCP:
		m.Protocol = ProtocolTCP
	case "udp":
		return Mapping{}, errInvalid("Publish a TCP port.", "UDP ports are not supported: Sandpit publishes TCP ports only")
	default:
		return Mapping{}, errInvalid("Publish a TCP port.", "the protocol %q is not supported: Sandpit publishes TCP ports only",
			cleanText(m.Protocol, 32))
	}
	if m.HostPort == 0 {
		return Mapping{}, errInvalid("Give a host port from 1 to 65535.", "host port 0 is not correct")
	}
	if m.GuestPort == 0 {
		return Mapping{}, errInvalid("Give a guest port from 1 to 65535.", "guest port 0 is not correct")
	}
	return m, nil
}

// HostAddr returns the host address and port of the listener. A zero
// HostIP gives DefaultHostIP, and an IPv4-mapped address gives the IPv4
// address, as in Validate.
func (m Mapping) HostAddr() netip.AddrPort { return hostKey(m) }

// String returns the mapping in the form "127.0.0.1:8080 -> 3000/tcp".
func (m Mapping) String() string {
	proto := m.Protocol
	if proto == "" {
		proto = ProtocolTCP
	}
	return fmt.Sprintf("%s -> %d/%s", m.HostAddr(), m.GuestPort, proto)
}

// SameAs reports whether m and o forward the same host address and port to
// the same guest port with the same protocol. It ignores CreatedAt and
// Auto.
func (m Mapping) SameAs(o Mapping) bool {
	return hostKey(m) == hostKey(o) && m.GuestPort == o.GuestPort && proto(m) == proto(o)
}

// SameGuest reports whether m and o forward the same host address to the
// same guest port with the same protocol, on any host port.
func (m Mapping) SameGuest(o Mapping) bool {
	return hostIP(m) == hostIP(o) && m.GuestPort == o.GuestPort && proto(m) == proto(o)
}

// Overlaps reports whether m and o cannot listen at the same time: they
// have the same protocol and host port, and their host addresses overlap.
// Two host addresses overlap when they are the same. An unspecified
// address also overlaps each address of its family: 0.0.0.0 overlaps each
// IPv4 address. :: overlaps each IPv6 address and each IPv4 address,
// because a listener on :: also accepts IPv4 connections (dual stack).
func (m Mapping) Overlaps(o Mapping) bool {
	return m.HostPort == o.HostPort && proto(m) == proto(o) && addrsOverlap(hostIP(m), hostIP(o))
}

// addrsOverlap reports whether listeners on a and b with the same port
// cannot both exist.
func addrsOverlap(a, b netip.Addr) bool {
	switch {
	case a == b:
		return true
	case a.IsUnspecified() && a.Is6(), b.IsUnspecified() && b.Is6():
		return true
	case a.IsUnspecified():
		return b.Is4()
	case b.IsUnspecified():
		return a.Is4()
	}
	return false
}

// hostIP returns the host address of m in the form that Validate gives.
func hostIP(m Mapping) netip.Addr {
	if !m.HostIP.IsValid() {
		return DefaultHostIP()
	}
	return m.HostIP.Unmap()
}

// hostKey returns the host address and port of m in the form that
// Validate gives.
func hostKey(m Mapping) netip.AddrPort { return netip.AddrPortFrom(hostIP(m), m.HostPort) }

// proto returns the protocol of m in the form that Validate gives.
func proto(m Mapping) string {
	if m.Protocol == "" {
		return ProtocolTCP
	}
	return strings.ToLower(m.Protocol)
}

// hostSpec returns the host part of a mapping in the form of the CLI
// command "sandpit port rm": the port alone for DefaultHostIP, otherwise
// the address and the port.
func hostSpec(addr netip.AddrPort) string {
	if addr.Addr() == DefaultHostIP() {
		return strconv.Itoa(int(addr.Port()))
	}
	return addr.String()
}
