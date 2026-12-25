package tui

import (
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// addMCP adds MCP servers for the sandbox claude-app.
func (h *harness) addMCP() {
	yes := true
	for _, n := range []string{"docs", "tickets", "tracker", "zoo"} {
		h.srv.AddMCPServer(api.McpServer{Name: ptr(n), Scope: ptr("claude-app"), Transport: api.McpTransportHTTP, Url: ptr("https://" + n + ".example.com/mcp"), Approved: &yes, Enabled: &yes})
	}
	h.srv.SetMCPStatus("claude-app",
		api.McpServerStatus{Name: "docs", State: api.McpServerStatusStateReady, Tools: 12},
		api.McpServerStatus{Name: "tickets", State: api.McpServerStatusStateNeedsApproval},
		api.McpServerStatus{Name: "tracker", State: api.McpServerStatusStateNeedsLogin, Error: ptr("the server wants a login")},
		api.McpServerStatus{Name: "zoo", State: api.McpServerStatusStateFailed, Error: ptr("connection refused\x1b[2J\u202e")},
	)
}

// TestMCPPart checks the MCP part: the states, the command that helps, the
// error of a server, and the row of the Info part.
func TestMCPPart(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.addMCP()
	h.start()
	h.waitReady()
	h.press("enter")
	h.waitText("4 servers, 1 waits for approval, 1 needs a login, 1 failed")
	h.press("h")
	h.waitText("[MCP]")
	h.press("down")
	h.waitText("sandpit mcp approve tickets --sandbox claude-app")
	h.golden()
	h.press("down")
	h.waitText("sandpit mcp login tracker --sandbox claude-app")
	h.press("down")
	h.waitText("Error: connection refused")

	// Enter connects to the servers.
	before := len(h.srv.RequestsTo("GET", "/v1/sandboxes/claude-app/mcp"))
	h.press("enter")
	h.waitFor("the check", func(m *model) bool {
		return len(h.srv.RequestsTo("GET", "/v1/sandboxes/claude-app/mcp")) > before && !detailOf(m).mcp.checking
	})
	// An event of a server reads the state again.
	h.srv.SetMCPStatus("claude-app", api.McpServerStatus{Name: "zoo", State: api.McpServerStatusStateReady, Tools: 1})
	h.srv.Publish("mcp.server", "claude-app", map[string]any{"sandbox": "id-claude-app", "name": "zoo", "state": "ready"})
	h.waitText("4 servers, 1 waits for approval, 1 needs a login.")
}

// TestMCPPartEmpty checks a sandbox with no servers, and a daemon that does
// not know the endpoint.
func TestMCPPartEmpty(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	h.press("enter")
	h.waitText("[Info]")
	h.press("h")
	h.waitText("[MCP]")
	h.waitFor("the state", func(m *model) bool { return detailOf(m).mcp.m != nil })
	if len(h.srv.RequestsTo("GET", "/v1/sandboxes/claude-app/mcp")) != 1 {
		t.Error("the view did not read the state one time")
	}
	h.press("enter")
	h.waitText("[MCP]")
}

// TestMCPCommand checks the command for a server, also with a name that is
// not safe for a shell.
func TestMCPCommand(t *testing.T) {
	last := &api.McpServerResult{State: api.McpServerResultStateNeedsLogin}
	for _, tt := range []struct {
		s    api.McpServerStatus
		want string
	}{
		{api.McpServerStatus{Name: "a", Scope: "global", State: api.McpServerStatusStateNeedsApproval}, "sandpit mcp approve a"},
		{api.McpServerStatus{Name: "a", Scope: "box", State: api.McpServerStatusStateNeedsLogin}, "sandpit mcp login a --sandbox box"},
		{api.McpServerStatus{Name: "a b;c", Scope: "global", State: api.McpServerStatusStateNeedsApproval}, "sandpit mcp approve 'a b;c'"},
		{api.McpServerStatus{Name: "a", Scope: "global", State: api.McpServerStatusStateStopped, LastResult: last}, "sandpit mcp login a"},
		{api.McpServerStatus{Name: "a", Scope: "global", State: api.McpServerStatusStateReady}, ""},
	} {
		if got := mcpCommand(tt.s); got != tt.want {
			t.Errorf("mcpCommand(%+v) = %q, want %q", tt.s, got, tt.want)
		}
	}
}
