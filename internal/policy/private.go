package policy

import "net/netip"

// privateV4 are the blocked IPv4 ranges.
var privateV4 = mustPrefixes(
	"0.0.0.0/8",          // "this network", unspecified
	"10.0.0.0/8",         // private (RFC 1918)
	"100.64.0.0/10",      // carrier-grade NAT (RFC 6598)
	"100.100.100.200/32", // Alibaba Cloud metadata (also in 100.64.0.0/10)
	"127.0.0.0/8",        // loopback
	"168.63.129.16/32",   // Azure platform address (WireServer)
	"169.254.0.0/16",     // link-local, cloud metadata 169.254.169.254
	"172.16.0.0/12",      // private (RFC 1918)
	"192.0.0.0/24",       // IETF protocol assignments
	"192.0.2.0/24",       // documentation (TEST-NET-1)
	"192.88.99.0/24",     // 6to4 relay anycast (deprecated)
	"192.168.0.0/16",     // private (RFC 1918)
	"198.18.0.0/15",      // benchmarks
	"198.51.100.0/24",    // documentation (TEST-NET-2)
	"203.0.113.0/24",     // documentation (TEST-NET-3)
	"224.0.0.0/4",        // multicast
	"240.0.0.0/4",        // reserved, and 255.255.255.255 (broadcast)
)

// privateV6 are the blocked IPv6 ranges.
var privateV6 = mustPrefixes(
	"::/96",          // unspecified, loopback and IPv4-compatible (deprecated)
	"100::/64",       // discard only
	"64:ff9b:1::/48", // local-use NAT64 (RFC 8215)
	"2001:2::/48",    // benchmarks
	"2001:db8::/32",  // documentation
	"3fff::/20",      // documentation (RFC 9637)
	"fc00::/7",       // unique local (RFC 4193), AWS metadata fd00:ec2::254
	"fe80::/10",      // link-local
	"fec0::/10",      // site-local (deprecated)
	"ff00::/8",       // multicast
)

// Ranges that embed an IPv4 address. The address is private when the
// embedded IPv4 address is private.
var (
	nat64Prefix      = netip.MustParsePrefix("64:ff9b::/96")    // RFC 6052, last 32 bits
	translatedPrefix = netip.MustParsePrefix("::ffff:0:0:0/96") // RFC 2765, last 32 bits
	sixToFourPrefix  = netip.MustParsePrefix("2002::/16")       // RFC 3056, bits 16 to 47
)

func mustPrefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// isPrivate implements IsPrivate. An invalid address counts as private, so
// that a check fails closed.
func isPrivate(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.WithZone("").Unmap()
	if ip.Is4() {
		for _, p := range privateV4 {
			if p.Contains(ip) {
				return true
			}
		}
		return false
	}
	for _, p := range privateV6 {
		if p.Contains(ip) {
			return true
		}
	}
	b := ip.As16()
	switch {
	case nat64Prefix.Contains(ip), translatedPrefix.Contains(ip):
		return isPrivate(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	case sixToFourPrefix.Contains(ip):
		return isPrivate(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	}
	return false
}
