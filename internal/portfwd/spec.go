package portfwd

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// MaxSpec is the longest port spec that ParseSpec and ParseHostSpec read.
// The longest correct spec is shorter than 80 bytes.
const MaxSpec = 128

// The forms and the examples of a port spec, for the hints.
const (
	// SpecForm is the form of a publish spec (ParseSpec).
	SpecForm = "[[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp]"
	// HostSpecForm is the form of a host spec (ParseHostSpec).
	HostSpecForm = "[HOST_IP:]HOST_PORT[:GUEST_PORT]"

	specExample     = "8080:3000"
	hostSpecExample = "8080"
)

// Spec is one port of a port spec from the user, for example
// "127.0.0.1:8080:3000" for the command "sandpit port publish" or for the
// ports of an environment file. ParseSpec and ParseHostSpec return it in
// the normal form of Mapping.Validate.
type Spec struct {
	// HostIP is the host address. It is not valid when the spec has no
	// host address. The daemon then uses DefaultHostIP.
	HostIP netip.Addr
	// HostPort is the host port. 0 means that the daemon selects a free
	// host port (Registry.ReserveFree). It is never 0 in a host spec.
	HostPort uint16
	// GuestPort is the guest port, from 1 to 65535. In a host spec, 0
	// means each guest port.
	GuestPort uint16
}

// Host returns the host part of p: the port alone when p has no host
// address, else the address and the port, for example [::1]:8080.
func (p Spec) Host() string {
	if !p.HostIP.IsValid() {
		return strconv.Itoa(int(p.HostPort))
	}
	return netip.AddrPortFrom(p.HostIP, p.HostPort).String()
}

// String returns p in the form of ParseSpec, for example
// 127.0.0.1:8080:3000/tcp, or 3000/tcp for a free host port. For a host
// spec with no guest port, it returns the host part.
func (p Spec) String() string {
	switch {
	case p.GuestPort == 0:
		return p.Host()
	case p.HostPort == 0 && !p.HostIP.IsValid():
		return fmt.Sprintf("%d/%s", p.GuestPort, ProtocolTCP)
	}
	return fmt.Sprintf("%s:%d/%s", p.Host(), p.GuestPort, ProtocolTCP)
}

// Mapping returns the mapping of p in its normal form. With no host
// address, the mapping has DefaultHostIP. A free host port gives the host
// port 0, which only Registry.ReserveFree accepts.
func (p Spec) Mapping() Mapping {
	ip := p.HostIP
	if !ip.IsValid() {
		ip = DefaultHostIP()
	}
	return Mapping{HostIP: ip, HostPort: p.HostPort, GuestPort: p.GuestPort, Protocol: ProtocolTCP}
}

// specParser parses one port spec and makes its errors.
type specParser struct {
	spec string
	// hostOnly is true for a host spec.
	hostOnly bool
}

// example returns the example of the form of the spec, for the hints.
func (sp specParser) example() string {
	if sp.hostOnly {
		return hostSpecExample
	}
	return specExample
}

// fail returns the error for a bad spec. The message starts with the spec,
// quoted and cut to MaxSpec bytes. An empty hint gives the hint with the
// form of the spec.
func (sp specParser) fail(hint, format string, args ...any) error {
	if hint == "" {
		form := SpecForm
		if sp.hostOnly {
			form = HostSpecForm
		}
		hint = "Use " + form + ", for example " + sp.example() + "."
	}
	spec := sp.spec
	if len(spec) > MaxSpec {
		spec = spec[:MaxSpec] + "..."
	}
	return errInvalid(hint, "bad port %q: %s", spec, fmt.Sprintf(format, args...))
}

// ParseSpec parses a publish spec: [[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp].
// An IPv6 HOST_IP is in brackets, for example [::1]:8080:3000. HOST_IP is
// an IP address or localhost, which is 127.0.0.1. The case of the protocol
// does not matter.
//
// With GUEST_PORT alone, or with 0 or nothing as the HOST_PORT, the daemon
// selects a free host port: the Spec has the host port 0.
//
// HOST_PORT and GUEST_PORT can be ranges with the same number of ports,
// for example 8000-8010:3000-3010. A range has at most MaxMappings ports.
// ParseSpec returns one Spec for each port, in the order of the range.
//
// The error is an *Error of the kind ErrInvalid. Its message starts with
// "bad port" and the quoted spec, and its hint tells the correct form.
func ParseSpec(s string) ([]Spec, error) {
	sp := specParser{spec: s}
	ip, ports, proto, err := sp.split()
	if err != nil {
		return nil, err
	}
	var host portRange
	guest := ports[0]
	if len(ports) == 2 {
		guest = ports[1]
		if ports[0] != "" || !ip.IsValid() {
			if host, err = sp.parseRange(ports[0], "host port"); err != nil {
				return nil, err
			}
		}
	} else if ip.IsValid() {
		at := netip.AddrPortFrom(ip, 8080).String()
		free := netip.AddrPortFrom(ip, 0).String()
		return nil, sp.fail("Give a host port, for example "+at+":3000. For a free host port, use "+free+":3000.",
			"the spec has a host address and only one port")
	}
	g, err := sp.parseRange(guest, "guest port")
	if err != nil {
		return nil, err
	}
	return sp.specs(ip, host, g, proto)
}

// ParseHostSpec parses a host spec, as for "sandpit port rm":
// [HOST_IP:]HOST_PORT[:GUEST_PORT]. The rules and the errors are as for
// ParseSpec, but the host port is not 0. With no guest port, the GuestPort
// of each Spec is 0.
func ParseHostSpec(s string) ([]Spec, error) {
	sp := specParser{spec: s, hostOnly: true}
	ip, ports, proto, err := sp.split()
	if err != nil {
		return nil, err
	}
	host, err := sp.parseRange(ports[0], "host port")
	if err != nil {
		return nil, err
	}
	var guest portRange
	if len(ports) == 2 {
		if guest, err = sp.parseRange(ports[1], "guest port"); err != nil {
			return nil, err
		}
	}
	return sp.specs(ip, host, guest, proto)
}

// split splits a spec into its host address (not valid when the spec has
// none), its one or two port fields and its protocol.
func (sp specParser) split() (ip netip.Addr, ports []string, proto string, err error) {
	none := netip.Addr{}
	if len(sp.spec) > MaxSpec {
		return none, nil, "", sp.fail("", "the spec is longer than %d bytes", MaxSpec)
	}
	s, proto, hasProto := strings.Cut(sp.spec, "/")
	switch {
	case hasProto && proto == "":
		return none, nil, "", sp.fail("Write /tcp, or leave out the protocol.", "the protocol after / is empty")
	case strings.ContainsRune(proto, ':'):
		return none, nil, "", sp.fail("", "the protocol must come last, after the guest port")
	case s == "" && sp.hostOnly:
		return none, nil, "", sp.fail("", "the host port is empty")
	case s == "":
		return none, nil, "", sp.fail("", "the guest port is empty")
	}
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return none, nil, "", sp.fail("Put an IPv6 address in brackets, for example [::1]:"+sp.example()+".", "the IPv6 address has no closing bracket")
		}
		rest, ok := strings.CutPrefix(s[end+1:], ":")
		if !ok {
			return none, nil, "", sp.fail("Give the host port after the address, for example [::1]:"+sp.example()+".", "no host port after the address")
		}
		if ip, err = sp.parseIP(s[1:end], true); err != nil {
			return none, nil, "", err
		}
		if ports = strings.Split(rest, ":"); len(ports) > 2 {
			return none, nil, "", sp.fail("", "too many ports after the host address")
		}
		return ip, ports, proto, nil
	}
	ports = strings.Split(s, ":")
	if len(ports) > 2 {
		// An IPv6 address with no brackets: the spec, or the spec with
		// no guest port, or the spec with no ports.
		for v := s; strings.Contains(v, ":"); v = v[:strings.LastIndexByte(v, ':')] {
			if a, err := netip.ParseAddr(v); err == nil && a.Is6() {
				return none, nil, "", sp.fail("Put an IPv6 address in brackets, for example [::1]:"+sp.example()+".", "an IPv6 address must be in brackets")
			}
		}
	}
	switch {
	case len(ports) > 3:
		return none, nil, "", sp.fail("", "the spec has too many parts")
	case len(ports) == 3, len(ports) == 2 && isAddr(ports[0]):
		if ip, err = sp.parseIP(ports[0], false); err != nil {
			return none, nil, "", err
		}
		ports = ports[1:]
	}
	return ip, ports, proto, nil
}

// isAddr tells if the first field of a spec with two fields is a host
// address and not a port.
func isAddr(s string) bool {
	return strings.EqualFold(s, localhost) || strings.Contains(s, ".")
}

// parseIP parses the host address of a spec. bracket tells if the address
// was in brackets.
func (sp specParser) parseIP(s string, bracket bool) (netip.Addr, error) {
	switch {
	case s == "":
		return netip.Addr{}, sp.fail("Leave out HOST_IP to use 127.0.0.1, or give an IP address.", "the host address is empty")
	case strings.EqualFold(s, localhost) && !bracket:
		return DefaultHostIP(), nil
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, sp.fail("Use an IP address or localhost, for example 127.0.0.1 or [::1]. Another host name is not correct.",
			"the host address %q is not an IP address", s)
	}
	if bracket != ip.Is6() {
		if bracket {
			return netip.Addr{}, sp.fail("Write an IPv4 address with no brackets, for example 127.0.0.1:"+sp.example()+".",
				"brackets are only for an IPv6 address")
		}
		return netip.Addr{}, sp.fail("Put an IPv6 address in brackets, for example [::1]:"+sp.example()+".", "an IPv6 address must be in brackets")
	}
	return ip, nil
}

// portRange is a range of ports, with both ends. The zero value is the
// port 0.
type portRange struct{ first, last uint16 }

// len returns the number of ports of r.
func (r portRange) len() int { return int(r.last) - int(r.first) + 1 }

// String returns r in the form of a spec.
func (r portRange) String() string {
	if r.first == r.last {
		return strconv.Itoa(int(r.first))
	}
	return fmt.Sprintf("%d-%d", r.first, r.last)
}

// parseRange parses a port, or a range of ports such as 3000-3010. what is
// "host port" or "guest port".
func (sp specParser) parseRange(s, what string) (portRange, error) {
	a, b, isRange := strings.Cut(s, "-")
	first, err := sp.parsePort(a, what, isRange)
	if err != nil || !isRange {
		return portRange{first, first}, err
	}
	last, err := sp.parsePort(b, what, true)
	if err != nil {
		return portRange{}, err
	}
	r := portRange{first, last}
	switch {
	case last < first:
		return portRange{}, sp.fail(fmt.Sprintf("Give the lower port first: %d-%d.", last, first), "the range of %ss %s ends before it starts", what, r)
	case r.len() > MaxMappings:
		return portRange{}, sp.fail(fmt.Sprintf("A sandbox can have at most %d published ports. Give a smaller range.", MaxMappings),
			"the range of %ss %s has %d ports, more than %d", what, r, r.len(), MaxMappings)
	}
	return r, nil
}

// parsePort parses a port from 1 to 65535. what is "host port" or "guest
// port". The host port of a publish spec can also be 0, but not in a
// range.
func (sp specParser) parsePort(s, what string, inRange bool) (uint16, error) {
	if s == "" {
		return 0, sp.fail("", "the %s is empty", what)
	}
	if len(s) > 5 || strings.Trim(s, "0123456789") != "" {
		return 0, sp.fail("", "the %s %q is not a number from 1 to 65535", what, s)
	}
	n, _ := strconv.Atoi(s)
	if n == 0 && what == "host port" && !sp.hostOnly && !inRange {
		return 0, nil
	}
	if n < 1 || n > 65535 {
		return 0, sp.fail("", "the %s %s is not from 1 to 65535", what, s)
	}
	return uint16(n), nil
}

// specs returns one Spec for each port of the ranges. A zero host range
// means a free host port for each guest port. A zero guest range means no
// guest port, in a host spec.
func (sp specParser) specs(ip netip.Addr, host, guest portRange, proto string) ([]Spec, error) {
	n := max(host.len(), guest.len())
	if host.first != 0 && guest.first != 0 && host.len() != guest.len() {
		return nil, sp.fail(fmt.Sprintf("Give two ranges with the same number of ports, for example 8000-%d:3000-%d.", 8000+n-1, 3000+n-1),
			"the host range %s and the guest range %s do not have the same number of ports", host, guest)
	}
	out := make([]Spec, n)
	for i := range out {
		p := Spec{HostIP: ip}
		if host.first != 0 {
			p.HostPort = host.first + uint16(i)
		}
		if guest.first != 0 {
			p.GuestPort = guest.first + uint16(i)
		}
		p, err := sp.validate(p, proto)
		if err != nil {
			return nil, err
		}
		out[i] = p
	}
	return out, nil
}

// validate applies the rules of Mapping.Validate to p, and returns p in
// their normal form. For example, an IPv4-mapped IPv6 address becomes the
// IPv4 address.
func (sp specParser) validate(p Spec, proto string) (Spec, error) {
	m := Mapping{HostIP: p.HostIP, HostPort: max(p.HostPort, 1), GuestPort: max(p.GuestPort, 1), Protocol: proto}
	v, err := m.Validate()
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			return Spec{}, sp.fail(pe.Hint, "%s", pe.Message)
		}
		return Spec{}, sp.fail("", "%v", err)
	}
	if p.HostIP.IsValid() {
		p.HostIP = v.HostIP
	}
	return p, nil
}
