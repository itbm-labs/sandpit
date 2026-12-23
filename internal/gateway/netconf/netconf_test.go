package netconf

import (
	"net"
	"strconv"
	"strings"
	"testing"
)

// The MCP gateway names fit together, and NO_PROXY has the names that the
// guest reaches directly.
func TestMCPNames(t *testing.T) {
	if MCPName != "mcp.sandpit.internal" || MCPPort != 8811 || MCPURL != "http://mcp.sandpit.internal:8811/mcp" {
		t.Fatalf("values %q %d %q", MCPName, MCPPort, MCPURL)
	}
	if want := "http://" + net.JoinHostPort(MCPName, strconv.Itoa(MCPPort)) + "/mcp"; MCPURL != want {
		t.Errorf("MCPURL %q, want %q", MCPURL, want)
	}
	if want := "http://" + net.JoinHostPort(MirrorName, strconv.Itoa(MirrorPort)); MirrorURL != want {
		t.Errorf("MirrorURL %q, want %q", MirrorURL, want)
	}
	names := strings.Split(NoProxy, ",")
	for _, n := range []string{"localhost", "127.0.0.1", "::1", MirrorName, MCPName} {
		found := false
		for _, m := range names {
			if m == n {
				found = true
			}
		}
		if !found {
			t.Errorf("NO_PROXY %q does not have %s", NoProxy, n)
		}
	}
	for _, p := range []int{ProxyPort, DNSPort, MirrorPort} {
		if p == MCPPort {
			t.Errorf("MCPPort %d is the port of another gateway service", MCPPort)
		}
	}
}
