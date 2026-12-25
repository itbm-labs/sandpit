package credentials

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// hostPattern is a parsed host pattern. It supports the forms that the
// built-in services use, with the same meaning as in package policy:
//
//   - "example.com": the exact host on any port.
//   - "*.example.com": one label. A "*" label can also be in the middle,
//     as in "bedrock-runtime.*.amazonaws.com".
//   - "**.example.com": one or more labels.
//   - "**": all host names.
//   - An IP address, also in brackets.
//   - Each form can have a ":port" suffix.
//
// This package does not import package policy, so that it has no
// dependency on the policy engine.
type hostPattern struct {
	raw    string
	labels []string // lower case; nil for an IP pattern
	ip     netip.Addr
	port   uint16 // 0 means all ports
	// owned makes a wildcard match only the names of the owner of its
	// domain. A name below a public suffix in the domain can have another
	// owner: "**.amazonaws.com" does not match "name.s3.amazonaws.com".
	owned bool
}

func parseHostPattern(s string) (hostPattern, error) {
	p := hostPattern{raw: s}
	if s == "" {
		return p, errors.New("empty host pattern")
	}
	host, port, err := splitHostPort(s)
	if err != nil {
		return p, fmt.Errorf("host pattern %q: %w", s, err)
	}
	p.port = port
	if ip, err := netip.ParseAddr(host); err == nil {
		p.ip = ip.Unmap()
		return p, nil
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return p, fmt.Errorf("host pattern %q: empty host", s)
	}
	host = netconf.Canonical(host)
	labels := strings.Split(host, ".")
	for i, l := range labels {
		switch {
		case l == "**" && i == 0:
		case l == "*":
		case validLabel(l):
		default:
			return p, fmt.Errorf("host pattern %q: bad label %q", s, l)
		}
	}
	p.labels = labels
	return p, nil
}

// validLabel tells if l is a host name label. It allows "_", which some
// real host names have.
func validLabel(l string) bool {
	if l == "" || len(l) > 63 {
		return false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// match tells if the pattern matches host and port. Port 0 means that the
// port is not known; it matches only a pattern with no port.
func (p hostPattern) match(host string, port uint16) bool {
	if p.port != 0 && port != p.port {
		return false
	}
	host = normalizeHost(host)
	if host == "" {
		return false
	}
	if p.ip.IsValid() {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Unmap() == p.ip
	}
	if _, err := netip.ParseAddr(host); err == nil {
		// A name pattern never matches an IP address.
		return false
	}
	hl := strings.Split(host, ".")
	pl := p.labels
	if p.owned && strings.HasPrefix(pl[0], "*") {
		// The name and the domain of the pattern must have the same owner.
		suffix, _ := publicsuffix.PublicSuffix(host)
		if strings.Count(suffix, ".")+1 >= len(pl)-1 {
			return false
		}
	}
	if pl[0] == "**" {
		rest := pl[1:]
		if len(rest) == 0 {
			return true
		}
		if len(hl) <= len(rest) {
			return false
		}
		return labelsMatch(rest, hl[len(hl)-len(rest):])
	}
	return len(hl) == len(pl) && labelsMatch(pl, hl)
}

func labelsMatch(pattern, host []string) bool {
	for i, l := range pattern {
		if host[i] == "" {
			return false
		}
		if l != "*" && l != host[i] {
			return false
		}
	}
	return true
}

// normalizeHost returns host in lower case with no brackets and no
// trailing dot. An alias of host.sandpit.internal gives that name, as in the
// gateway.
func normalizeHost(host string) string {
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	return netconf.Canonical(strings.TrimSuffix(strings.ToLower(host), "."))
}

// splitHostPort splits "host", "host:port", "[v6]", "[v6]:port" or a bare
// IPv6 address. The port is 0 when there is none.
func splitHostPort(s string) (string, uint16, error) {
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return "", 0, errors.New("missing ']'")
		}
		host, rest := s[1:end], s[end+1:]
		if rest == "" {
			return host, 0, nil
		}
		if rest[0] != ':' {
			return "", 0, errors.New("bad text after ']'")
		}
		port, err := parsePort(rest[1:])
		return host, port, err
	}
	switch strings.Count(s, ":") {
	case 0:
		return s, 0, nil
	case 1:
		host, ps, _ := strings.Cut(s, ":")
		port, err := parsePort(ps)
		return host, port, err
	default:
		// A bare IPv6 address.
		return s, 0, nil
	}
}

func parsePort(s string) (uint16, error) {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("bad port %q", s)
	}
	return uint16(n), nil
}

// splitRequestHost splits the host argument of Bound and Prepare. A bad
// port is ignored; the host then matches only patterns with no port.
func splitRequestHost(s string) (string, uint16) {
	if h, p, err := net.SplitHostPort(s); err == nil {
		port, perr := parsePort(p)
		if perr != nil {
			return h, 0
		}
		return h, port
	}
	return s, 0
}
