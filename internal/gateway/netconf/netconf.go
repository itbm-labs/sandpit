// Package netconf holds the fixed network addresses of a sandbox. The guest,
// the jailed helper and the daemon all use these values.
//
// Each sandbox has one virtual network card. Its only peer is the user-space
// network stack in the helper of that sandbox. Each sandbox has its own
// gateway, so the same addresses are used in all sandboxes.
package netconf

import "net/netip"

var (
	// GuestPrefix is the on-link network of the guest. It is a /30, so that
	// the guest sends all other traffic to the gateway.
	GuestPrefix = netip.MustParsePrefix("192.168.127.0/30")
	// GatewayIP is the address of the gateway, the default route of the guest.
	GatewayIP = netip.MustParseAddr("192.168.127.1")
	// GuestIP is the address of the guest.
	GuestIP = netip.MustParseAddr("192.168.127.2")
	// HostServicesIP is a virtual address. host.sandpit.internal resolves to
	// it. A connection to HostServicesIP:PORT goes to localhost:PORT on the
	// host, but only when a rule allows host.sandpit.internal:PORT.
	HostServicesIP = netip.MustParseAddr("192.168.127.254")
)

const (
	// GatewayMAC is the link address of the gateway network card.
	GatewayMAC = "5a:94:ef:e4:0c:dd"
	// GuestInterface is the name of the TAP device in the network namespace.
	GuestInterface = "eth0"
	// MTU is the MTU of the guest link of a microVM, and of the Docker
	// networks in all guests. The virtio network card of libkrun gives the
	// guest no larger MTU: it offers neither VIRTIO_NET_F_MTU nor mergeable
	// receive buffers, so the Linux driver has buffers for 1500 bytes only,
	// and drops a larger frame. A frame on the vsock link of OpenVMM has at
	// most guestproto.MaxNetFrame bytes.
	MTU = 1500
	// TAPMTU is the MTU of the TAP device of the gVisor backend. The device
	// only joins the guest and the helper, and the helper ends each
	// connection, so no path outside the host has to take the frames. With
	// about 44 times fewer frames than with 1500, a download needs about
	// half of the CPU time. A TAP device takes at most 65521.
	TAPMTU = 65520
	// ProxyPort is the port of the forward proxy on the gateway.
	ProxyPort = 3128
	// DNSPort is the DNS port. The gateway answers all DNS queries.
	DNSPort = 53
	// GatewayName resolves to GatewayIP in the guest.
	GatewayName = "gateway.sandpit.internal"
	// HostName resolves to HostServicesIP in the guest.
	HostName = "host.sandpit.internal"
	// ProxyURL is the value of HTTP_PROXY and HTTPS_PROXY in the guest.
	ProxyURL = "http://gateway.sandpit.internal:3128"
	// MirrorPort is the port of the registry mirror on the gateway.
	MirrorPort = 5000
	// MirrorName resolves to GatewayIP in the guest. The gateway serves the
	// registry mirror at MirrorName:MirrorPort, with plain HTTP.
	MirrorName = "registry.sandpit.internal"
	// MirrorURL is the URL of the registry mirror in the guest. The daemon
	// puts it in the guest config when the mirror is on.
	MirrorURL = "http://registry.sandpit.internal:5000"
	// MCPPort is the port of the MCP gateway on the gateway.
	MCPPort = 8811
	// MCPName resolves to GatewayIP in the guest. The gateway serves the
	// MCP gateway of the sandbox at MCPName:MCPPort, with plain HTTP.
	MCPName = "mcp.sandpit.internal"
	// MCPURL is the URL of the MCP gateway in the guest.
	MCPURL = "http://mcp.sandpit.internal:8811/mcp"
	// NoProxy is the value of NO_PROXY in the guest. It has MirrorName and
	// MCPName, so that clients connect to the mirror and to the MCP
	// gateway directly and not through the forward proxy.
	NoProxy = "localhost,127.0.0.1,::1,registry.sandpit.internal,mcp.sandpit.internal"
	// NoProxyDocker is the value of NO_PROXY in a guest with Docker. It
	// also has the private range of the first Docker networks, so that a
	// client in the sandbox connects directly to the address of a
	// container. The gateway cannot reach a container. A connection to
	// another address of the range takes the transparent path, with the
	// same policy.
	NoProxyDocker = NoProxy + ",172.16.0.0/12"
)

// HostAliases are other names of HostName in the guest. Docker has these
// names for the host, so many development settings use them.
var HostAliases = [...]string{"host.docker.internal", "gateway.docker.internal"}

// IsHostAlias tells if name is one of HostAliases. name is in lower case,
// with no trailing dot.
func IsHostAlias(name string) bool {
	for _, a := range HostAliases {
		if name == a {
			return true
		}
	}
	return false
}

// Canonical returns HostName for one of HostAliases, and any other name with
// no change. name is in lower case, with no trailing dot.
func Canonical(name string) string {
	if IsHostAlias(name) {
		return HostName
	}
	return name
}

// GuestPrefixLen is the prefix length of the guest address.
const GuestPrefixLen = 30
