package server

import "testing"

func TestMCPLoginStub(t *testing.T) {
	expectStubs(t, "The MCP gateway", []stubRoute{
		{"POST", "/v1/mcp/servers/global/github/login", map[string]any{}},
		{"DELETE", "/v1/mcp/servers/global/github/login", nil},
	})
}
