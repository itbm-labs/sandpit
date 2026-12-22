package portfwd

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// MaxSpec is the longest port spec that ParseSpec and ParseHostSpec read.
// The longest correct spec is shorter than 64 bytes.
const MaxSpec = 128

// The forms and the examples of a port spec, for the hints.
const (
	// SpecForm is the form of a publish spec (ParseSpec).
	SpecForm = "[HOST_IP:]HOST_PORT:GUEST_PORT[/tcp]"
	// HostSpecForm is the form of a host spec (ParseHostSpec).
	HostSpecForm = "[HOST_IP:]HOST_PORT"

	specExample     = "8080:3000"
	hostSpecExample = "8080"
)

// Spec is a port spec from the user, for example "127.0.0.1:8080:3000" for
// the command "sandpit port publish" or for the ports of an environment
// file. ParseSpec and ParseHostSpec return it in the normal form of
// Mapping.Validate.
type Spec struct {
	// HostIP is the host address. It is not valid when the spec has no
	// host address. The daemon then uses DefaultHostIP.
	HostIP netip.Addr
	// HostPort is the host port, from 1 to 65535.
	HostPort uint16
	// GuestPort is the guest port, from 1 to 65535. It is 0 in a host
	// spec.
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
// 127.0.0.1:8080:3000/tcp. For a host spec, it returns the host part.
func (p Spec) String() string {
	if p.GuestPort == 0 {
		return p.Host()
	}
	return fmt.Sprintf("%s:%d/%s", p.Host(), p.GuestPort, ProtocolTCP)
}

// Mapping returns the mapping of p in its normal form. With no host
// address, the mapping has DefaultHostIP.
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

// ParseSpec parses a publish spec: [HOST_IP:]HOST_PORT:GUEST_PORT[/tcp].
// An IPv6 HOST_IP is in brackets, for example [::1]:8080:3000. HOST_IP
// must be an IP address, so localhost is not correct. The case of the
// protocol does not matter.
//
// The error is an *Error of the kind ErrInvalid. Its message starts with
// "bad port" and the quoted spec, and its hint tells the correct form.
func ParseSpec(s string) (Spec, error) {
	sp := specParser{spec: s}
	if len(s) > MaxSpec {
		return Spec{}, sp.fail("", "the spec is longer than %d bytes", MaxSpec)
	}
	body, proto, hasProto := strings.Cut(s, "/")
	switch {
	case hasProto && proto == "":
		return Spec{}, sp.fail("Write /tcp, or leave out the protocol.", "the protocol after / is empty")
	case strings.ContainsRune(proto, ':'):
		return Spec{}, sp.fail("", "the protocol must come last, after the guest port")
	}
	i := strings.LastIndexByte(body, ':')
	if i < 0 {
		return Spec{}, sp.fail("", "give a host port and a guest port")
	}
	p, err := sp.parseHost(body[:i])
	if err != nil {
		return Spec{}, err
	}
	if p.GuestPort, err = sp.parsePort(body[i+1:], "guest port"); err != nil {
		return Spec{}, err
	}
	return sp.validate(p, proto)
}

// ParseHostSpec parses a host spec, as for "sandpit port rm":
// [HOST_IP:]HOST_PORT. An IPv6 HOST_IP is in brackets, for example
// [::1]:8080. The errors are as for ParseSpec.
func ParseHostSpec(s string) (Spec, error) {
	sp := specParser{spec: s, hostOnly: true}
	if len(s) > MaxSpec {
		return Spec{}, sp.fail("", "the spec is longer than %d bytes", MaxSpec)
	}
	if q, err := ParseSpec(s); err == nil {
		return Spec{}, sp.fail("Use "+HostSpecForm+", for example "+q.Host()+".", "give only the host part of the port, with no guest port")
	}
	if strings.Contains(s, "/") {
		return Spec{}, sp.fail("", "give only the host part of the port, with no protocol")
	}
	p, err := sp.parseHost(s)
	if err != nil {
		return Spec{}, err
	}
	return sp.validate(p, "")
}

// parseHost parses [HOST_IP:]HOST_PORT.
func (sp specParser) parseHost(s string) (Spec, error) {
	var (
		p       Spec
		ip      string
		port    string
		hasIP   bool
		bracket bool
	)
	switch {
	case strings.HasPrefix(s, "["):
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return p, sp.fail("Put an IPv6 address in brackets, for example [::1]:"+sp.example()+".", "the IPv6 address has no closing bracket")
		}
		rest, ok := strings.CutPrefix(s[end+1:], ":")
		if !ok {
			return p, sp.fail("Give the host port after the address, for example [::1]:"+sp.example()+".", "no host port after the address")
		}
		ip, port, hasIP, bracket = s[1:end], rest, true, true
	case strings.Count(s, ":") == 0:
		port = s
	case strings.Count(s, ":") == 1:
		ip, port, _ = strings.Cut(s, ":")
		hasIP = true
	default:
		return p, sp.fail("Put an IPv6 address in brackets, for example [::1]:"+sp.example()+".", "an IPv6 address must be in brackets")
	}
	if hasIP {
		addr, err := sp.parseIP(ip, bracket)
		if err != nil {
			return p, err
		}
		p.HostIP = addr
	}
	var err error
	p.HostPort, err = sp.parsePort(port, "host port")
	return p, err
}

// parseIP parses the host address of a spec. bracket tells if the address
// was in brackets.
func (sp specParser) parseIP(s string, bracket bool) (netip.Addr, error) {
	switch {
	case s == "":
		return netip.Addr{}, sp.fail("Leave out HOST_IP to use 127.0.0.1, or give an IP address.", "the host address is empty")
	case strings.EqualFold(s, "localhost"):
		return netip.Addr{}, sp.fail("Use 127.0.0.1 or [::1], for example 127.0.0.1:"+sp.example()+".",
			"the host address must be an IP address, not localhost")
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, sp.fail("Use an IP address, for example 127.0.0.1 or [::1]. A host name is not correct.",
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

// parsePort parses a port from 1 to 65535. what is "host port" or "guest
// port".
func (sp specParser) parsePort(s, what string) (uint16, error) {
	if s == "" {
		return 0, sp.fail("", "the %s is empty", what)
	}
	if len(s) > 5 || strings.Trim(s, "0123456789") != "" {
		return 0, sp.fail("", "the %s %q is not a number from 1 to 65535", what, s)
	}
	n, _ := strconv.Atoi(s)
	if n == 0 && what == "host port" {
		return 0, sp.fail("Give a host port from 1 to 65535. Sandpit does not select a free host port.", "host port 0 is not correct")
	}
	if n < 1 || n > 65535 {
		return 0, sp.fail("", "the %s %s is not from 1 to 65535", what, s)
	}
	return uint16(n), nil
}

// validate applies the rules of Mapping.Validate to p, and returns p in
// their normal form. For example, an IPv4-mapped IPv6 address becomes the
// IPv4 address.
func (sp specParser) validate(p Spec, proto string) (Spec, error) {
	m := Mapping{HostIP: p.HostIP, HostPort: p.HostPort, GuestPort: max(p.GuestPort, 1), Protocol: proto}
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
