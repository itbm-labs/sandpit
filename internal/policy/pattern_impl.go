package policy

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"golang.org/x/net/idna"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// Limits of host patterns and host names.
const (
	maxPatternLen = 300
	maxNameLen    = 253
	maxLabelLen   = 63
)

// Wildcard values of a Pattern.
const (
	wildOne  = "*"   // "*.example.com"
	wildDeep = "**." // "**.example.com"
	wildAll  = "**"  // "**"
)

var errWildcardPosition = errors.New(`a wildcard is allowed only at the start, as "*." or "**.", or as "**" alone`)

func parsePattern(s string) (Pattern, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Pattern{}, errors.New("the host pattern is empty")
	}
	if len(s) > maxPatternLen {
		return Pattern{}, fmt.Errorf("the host pattern is longer than %d bytes", maxPatternLen)
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c == 0x7f {
			return Pattern{}, fmt.Errorf("host pattern %q has a space or a control character", s)
		}
	}
	if _, rest, ok := strings.Cut(s, "://"); ok {
		// A URL can have a password, so the error does not repeat it.
		host, _, _ := strings.Cut(rest, "/")
		return Pattern{}, fmt.Errorf("the host pattern is a URL; give only the host%s", hostExample(host))
	}
	p, err := parsePatternLower(strings.ToLower(s))
	if err != nil {
		return Pattern{}, fmt.Errorf("host pattern %q: %w", s, err)
	}
	p.Raw = s
	return p, nil
}

func parsePatternLower(s string) (Pattern, error) {
	// An IPv6 address or range in brackets, with an optional port.
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return Pattern{}, errors.New(`"[" has no matching "]"`)
		}
		inner, rest := s[1:end], s[end+1:]
		if !strings.Contains(inner, ":") {
			return Pattern{}, errors.New("brackets are only for IPv6 addresses")
		}
		var port uint16
		if rest != "" {
			if rest[0] != ':' {
				return Pattern{}, errors.New(`only ":PORT" can follow "]"`)
			}
			var err error
			if port, err = parsePort(rest[1:]); err != nil {
				return Pattern{}, err
			}
		}
		pfx, err := parseAddrOrPrefix(inner)
		if err != nil {
			return Pattern{}, err
		}
		return ipPattern(pfx, port), nil
	}

	// An IP range without brackets: "10.0.0.0/8", "10.0.0.0/8:22" or
	// "2001:db8::/32".
	if i := strings.IndexByte(s, '/'); i >= 0 {
		addrPart, rest := s[:i], s[i+1:]
		bitsPart, portPart, hasPort := strings.Cut(rest, ":")
		addr, err := parseAddr(addrPart)
		if err != nil {
			return Pattern{}, err
		}
		var port uint16
		if hasPort {
			if addr.Is6() {
				return Pattern{}, errors.New("write an IPv6 range with a port in brackets, for example [2001:db8::/32]:443")
			}
			if port, err = parsePort(portPart); err != nil {
				return Pattern{}, err
			}
		}
		pfx, err := makePrefix(addr, bitsPart)
		if err != nil {
			return Pattern{}, err
		}
		return ipPattern(pfx, port), nil
	}

	// A bare IPv4 or IPv6 address.
	if strings.Count(s, ":") > 1 {
		addr, err := parseAddr(s)
		if err != nil {
			return Pattern{}, errors.New("this is not a valid IPv6 address; write an IPv6 address with a port as [2001:db8::1]:22")
		}
		return ipPattern(netip.PrefixFrom(addr, addr.BitLen()), 0), nil
	}

	hostPart := s
	var port uint16
	if i := strings.IndexByte(s, ':'); i >= 0 {
		var err error
		hostPart = s[:i]
		if port, err = parsePort(s[i+1:]); err != nil {
			return Pattern{}, err
		}
	}
	if hostPart == "" {
		return Pattern{}, errors.New("the host part is empty")
	}
	if addr, err := netip.ParseAddr(hostPart); err == nil {
		if addr.Zone() != "" {
			return Pattern{}, errors.New("an IP address with a zone is not allowed")
		}
		addr = addr.Unmap()
		return ipPattern(netip.PrefixFrom(addr, addr.BitLen()), port), nil
	}

	var p Pattern
	p.Port = port
	switch {
	case hostPart == wildAll:
		p.Wildcard, p.Host = wildAll, wildAll
	case strings.HasPrefix(hostPart, "**."):
		base, err := normaliseName(hostPart[3:])
		if err != nil {
			return Pattern{}, err
		}
		p.Wildcard, p.Host = wildDeep, "**."+base
	case strings.HasPrefix(hostPart, "*."):
		base, err := normaliseName(hostPart[2:])
		if err != nil {
			return Pattern{}, err
		}
		p.Wildcard, p.Host = wildOne, "*."+base
	default:
		if hostPart == "*" {
			return Pattern{}, errors.New(`use "**" for all hosts`)
		}
		name, err := normaliseName(hostPart)
		if err != nil {
			return Pattern{}, err
		}
		if port != 0 {
			// With no port, an alias stays as it is: see aliasNoPort.
			name = netconf.Canonical(name)
		}
		switch name {
		case netconf.HostName:
			if port == 0 {
				return Pattern{}, fmt.Errorf("%s needs a port, for example %s:8080", netconf.HostName, netconf.HostName)
			}
		case netconf.GatewayName:
			return Pattern{}, fmt.Errorf("%s is the gateway of the sandbox and cannot be a destination", netconf.GatewayName)
		}
		p.Host = name
	}
	return p, nil
}

func ipPattern(pfx netip.Prefix, port uint16) Pattern {
	pfx = canonicalPrefix(pfx)
	host := pfx.String()
	if pfx.IsSingleIP() {
		host = pfx.Addr().String()
	}
	return Pattern{Host: host, Prefix: pfx, Port: port}
}

// canonicalPrefix masks the prefix and changes IPv4-mapped IPv6 forms to
// IPv4.
func canonicalPrefix(pfx netip.Prefix) netip.Prefix {
	addr, bits := pfx.Addr(), pfx.Bits()
	if addr.Is4In6() && bits >= 96 {
		pfx = netip.PrefixFrom(addr.Unmap(), bits-96)
	}
	return pfx.Masked()
}

func parseAddr(s string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%q is not a valid IP address", s)
	}
	if addr.Zone() != "" {
		return netip.Addr{}, errors.New("an IP address with a zone is not allowed")
	}
	return addr, nil
}

func parseAddrOrPrefix(s string) (netip.Prefix, error) {
	addrPart, bitsPart, isRange := strings.Cut(s, "/")
	addr, err := parseAddr(addrPart)
	if err != nil {
		return netip.Prefix{}, err
	}
	if !isRange {
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	return makePrefix(addr, bitsPart)
}

func makePrefix(addr netip.Addr, bits string) (netip.Prefix, error) {
	if bits == "" || len(bits) > 3 || strings.Trim(bits, "0123456789") != "" {
		return netip.Prefix{}, fmt.Errorf("prefix length %q is not a number", bits)
	}
	n, _ := strconv.Atoi(bits)
	if n > addr.BitLen() {
		return netip.Prefix{}, fmt.Errorf("prefix length %d is too long for %s", n, addr)
	}
	return netip.PrefixFrom(addr, n), nil
}

func parsePort(s string) (uint16, error) {
	if s == "" {
		return 0, errors.New("the port is empty")
	}
	if len(s) > 5 || strings.Trim(s, "0123456789") != "" {
		return 0, fmt.Errorf("port %q is not a number", s)
	}
	n, _ := strconv.Atoi(s)
	if n < 1 || n > 65535 {
		return 0, fmt.Errorf("port %d is not in the range 1 to 65535", n)
	}
	return uint16(n), nil
}

// normaliseName validates a DNS host name and returns it in lower case,
// with no trailing dot, in its ASCII form.
func normaliseName(s string) (string, error) {
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return "", errors.New("the host name is empty")
	}
	if !isASCII(s) {
		a, err := idna.Lookup.ToASCII(s)
		if err != nil {
			return "", fmt.Errorf("%q is not a valid internationalised host name", s)
		}
		s = a
	}
	s = strings.ToLower(s)
	if len(s) > maxNameLen {
		return "", fmt.Errorf("the host name is longer than %d bytes", maxNameLen)
	}
	numeric := true
	labels := 0
	start := 0
	var last string
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] != '.' {
			c := s[i]
			switch {
			case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
			case c == '*':
				return "", errWildcardPosition
			default:
				return "", fmt.Errorf("the host name has a character that is not allowed: %q", c)
			}
			continue
		}
		label := s[start:i]
		switch {
		case label == "":
			return "", errors.New("the host name has an empty label")
		case len(label) > maxLabelLen:
			return "", fmt.Errorf("a label of the host name is longer than %d bytes", maxLabelLen)
		case label[0] == '-' || label[len(label)-1] == '-':
			return "", errors.New("a label of the host name starts or ends with a hyphen")
		}
		if !numericLabel(label) {
			numeric = false
		}
		labels++
		last = label
		start = i + 1
	}
	if strings.Trim(last, "0123456789") == "" {
		return "", errors.New("this is not a valid IP address or host name")
	}
	// Names such as "0x7f000001" or "0x7f.1" are IPv4 addresses for some
	// resolvers (inet_aton). Refuse them, so that they cannot open a private
	// address.
	if numeric && labels <= 4 {
		return "", errors.New("this is not a valid IP address or host name")
	}
	return s, nil
}

// numericLabel tells if a label is a decimal, octal or hexadecimal number.
func numericLabel(l string) bool {
	if strings.HasPrefix(l, "0x") {
		return strings.Trim(l[2:], "0123456789abcdef") == ""
	}
	return strings.Trim(l, "0123456789") == ""
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// isLocalhostName tells if name always resolves to a loopback address
// (RFC 6761).
func isLocalhostName(name string) bool {
	return name == "localhost" || strings.HasSuffix(name, ".localhost")
}

// normaliseHost reads a host from a request: a host name, an IP literal or
// an IPv6 literal in brackets. It returns the normalised name, or the
// address with no zone and no IPv4 mapping.
func normaliseHost(host string) (name string, ip netip.Addr, ok bool) {
	h := host
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
		addr, err := netip.ParseAddr(h)
		if err != nil || !addr.Is6() {
			return "", netip.Addr{}, false
		}
		return "", addr.WithZone("").Unmap(), true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return "", addr.WithZone("").Unmap(), true
	}
	n, err := normaliseName(h)
	if err != nil {
		return "", netip.Addr{}, false
	}
	return netconf.Canonical(n), netip.Addr{}, true
}

// aliasNoPort tells if p is an alias of host.sandpit.internal with no port.
// ParsePattern accepts it, because a policy file of an earlier version can
// have it: the alias was then a usual host name. In an allow rule, it
// matches nothing, and AddRule refuses it. In a deny rule, it matches all
// ports of the host service (see compile).
func (p Pattern) aliasNoPort() bool {
	return p.Wildcard == "" && !p.IsIP() && p.Port == 0 && netconf.IsHostAlias(p.Host)
}

// String returns the canonical form of the pattern.
func (p Pattern) String() string {
	var port string
	if p.Port != 0 {
		port = ":" + strconv.Itoa(int(p.Port))
	}
	if p.IsIP() {
		if port != "" && p.Prefix.Addr().Is6() {
			return "[" + p.Host + "]" + port
		}
	}
	return p.Host + port
}

func (p Pattern) portOK(port uint16) bool { return p.Port == 0 || p.Port == port }

func (p Pattern) matchHost(host string, port uint16) bool {
	if !p.portOK(port) {
		return false
	}
	name, ip, ok := normaliseHost(host)
	if !ok {
		return false
	}
	if ip.IsValid() {
		return p.matchAddr(ip)
	}
	return p.matchName(name)
}

func (p Pattern) matchIP(ip netip.Addr, port uint16) bool {
	if !ip.IsValid() || !p.portOK(port) {
		return false
	}
	return p.matchAddr(ip.WithZone("").Unmap())
}

func (p Pattern) couldMatchName(name string) bool {
	n, ip, ok := normaliseHost(name)
	if !ok {
		return false
	}
	if ip.IsValid() {
		return p.matchAddr(ip)
	}
	return p.matchName(n)
}

// matchName matches a normalised host name, on any port.
func (p Pattern) matchName(name string) bool {
	switch p.Wildcard {
	case "":
		return !p.IsIP() && p.Host != "" && name == p.Host
	case wildOne:
		suffix := p.Host[1:] // ".example.com"
		if name == netconf.HostName || len(name) <= len(suffix) || !strings.HasSuffix(name, suffix) {
			return false
		}
		return !strings.Contains(name[:len(name)-len(suffix)], ".")
	case wildDeep:
		suffix := p.Host[2:]
		return name != netconf.HostName && len(name) > len(suffix) && strings.HasSuffix(name, suffix)
	case wildAll:
		return name != netconf.HostName && name != netconf.GatewayName
	}
	return false
}

// matchAddr matches an address with no zone and no IPv4 mapping, on any
// port.
func (p Pattern) matchAddr(ip netip.Addr) bool {
	if p.IsIP() {
		return p.Prefix.Contains(ip)
	}
	if p.Wildcard == wildAll {
		return !isPrivate(ip) && ip != netconf.HostServicesIP
	}
	return false
}

// specificity ranks patterns for the choice of the rule that a decision
// reports. A larger value is more specific.
func (p Pattern) specificity() int {
	score := 0
	switch {
	case p.IsIP() && p.Prefix.IsSingleIP():
		score = 5000
	case p.IsIP():
		score = 4000 + p.Prefix.Bits()
	case p.Wildcard == "":
		score = 5000
	case p.Wildcard == wildOne:
		score = 3000 + strings.Count(p.Host, ".")
	case p.Wildcard == wildDeep:
		score = 2000 + strings.Count(p.Host, ".")
	default:
		score = 1000
	}
	if p.Port != 0 {
		score += 500
	}
	return score
}

// hostExample returns ", for example HOST" when host is a valid host
// pattern, and else "". The host of a URL can have a user name and a
// password, which no error shows.
func hostExample(host string) string {
	if strings.ContainsAny(host, "@?#") {
		return ""
	}
	if _, err := parsePatternLower(strings.ToLower(host)); err != nil {
		return ""
	}
	return ", for example " + host
}
