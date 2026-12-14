package cli

import "testing"

// TestPhaseGateMCP checks the gate of sandpit mcp serve. The change that
// ships the MCP server deletes this file and later_mcp.go.
func TestPhaseGateMCP(t *testing.T) {
	h := newHarness(t)
	checkPhaseGate(t, h, "The MCP server", 4, "mcp", "serve")
}
