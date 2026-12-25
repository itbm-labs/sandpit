package policy

import "net/netip"

// Pattern is a parsed host pattern.
//
// The forms are:
//
//   - "example.com": the exact host, on any port. It does not match subdomains.
//   - "example.com:443": the exact host on one port.
//   - "*.example.com": one subdomain level, such as "a.example.com". It does
//     not match "example.com" or "a.b.example.com".
//   - "**.example.com": subdomains at any depth. It does not match "example.com".
//   - "**": all host names and all public IP addresses. It never opens a
//     private address or host.sandpit.internal.
//   - "1.2.3.4", "1.2.3.4:22", "2001:db8::1", "[2001:db8::1]:22": one IP.
//   - "10.0.0.0/8", "192.168.50.0/24:5432", "2001:db8::/32",
//     "[2001:db8::/32]:443": an IP range (CIDR).
//   - "host.sandpit.internal:8080": the host service on port 8080. Only a
//     rule that names host.sandpit.internal can open it. The names
//     host.docker.internal and gateway.docker.internal are aliases of it.
//
// A port suffix is allowed on each form. Host names are compared in lower
// case with no trailing dot. Internationalised names are compared in their
// ASCII (punycode) form.
type Pattern struct {
	Raw string
	// Host is the host part in lower case, with "*." or "**." kept.
	Host string
	// Prefix is set for IP and CIDR patterns. A single IP is a /32 or /128.
	Prefix netip.Prefix
	// Port is 0 for all ports.
	Port uint16
	// Wildcard is "", "*" (one level), "**." (any depth) or "**" (all).
	Wildcard string
}

// ParsePattern parses and validates a host pattern.
func ParsePattern(s string) (Pattern, error) { return parsePattern(s) }

// IsIP tells if the pattern is an IP or CIDR pattern. Only these can open a
// private address.
func (p Pattern) IsIP() bool { return p.Prefix.IsValid() }

// MatchHost tells if the pattern matches a host name and port. An IP pattern
// matches only if host is an IP literal in its range.
func (p Pattern) MatchHost(host string, port uint16) bool { return p.matchHost(host, port) }

// MatchIP tells if an IP pattern matches the address and port.
func (p Pattern) MatchIP(ip netip.Addr, port uint16) bool { return p.matchIP(ip, port) }

// CouldMatchName tells if the pattern can match the name on some port. The
// DNS filter uses it.
func (p Pattern) CouldMatchName(name string) bool { return p.couldMatchName(name) }
