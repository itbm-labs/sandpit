package services

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// FuzzMcpText reads MCP data as JSON, as the daemon sends it: the MCP
// state of a sandbox and a list of definitions. It checks that the clean
// copies have safe text within the limits, and that the clean does not
// change its input.
func FuzzMcpText(f *testing.F) {
	f.Add([]byte(`{"enabled":true,"gateway_url":"http://mcp.sandpit.internal/mcp","servers":[{"name":"linear","scope":"global",`+
		`"state":"failed","transport":"http","tools":2,"error":"bad\u001b[31m\u202e","helper":"dev-mcp-x","last_call_at":"2026-01-02T03:04:05Z"}],`+
		`"tools":[{"name":"linear_search","server":"global/linear","allowed":true,"description":"<script>x</script>\u2028"}]}`),
		[]byte(`[{"name":"files","scope":"dev","source":"env","approved":false,"transport":"stdio","command":["npx","-y","\u0000"],`+
			`"env":{"A":"secret-ish"},"secrets":{"T":"tok"},"headers":{"X":"v"},"auth":{"secret":"s","kind":"header","header":"X-K",`+
			`"oauth":true,"client_id":"c","scopes":["a","b"]},"forward":["sampling"],"created_at":"2026-01-02T03:04:05Z"}]`))
	f.Add([]byte(`{"servers":[],"tools":[]}`), []byte(`[]`))
	f.Add([]byte(`null`), []byte(`null`))
	f.Add([]byte(`{"servers":[{"name":"\ud800","state":"","tools":-5}],"tools":[{"name":"","server":"","description":""}]}`),
		[]byte(`[{"transport":"","command":["","x"],"timeout_seconds":-3}]`))
	f.Fuzz(func(t *testing.T, state, defs []byte) {
		var m *api.SandboxMcp
		if json.Unmarshal(state, &m) == nil {
			before, _ := json.Marshal(m)
			out := cleanSandboxMcp(m)
			after, _ := json.Marshal(m)
			if string(before) != string(after) {
				t.Fatal("cleanSandboxMcp changed its input")
			}
			checkSandboxMcp(t, m, out)
		}
		var list []api.McpServer
		if json.Unmarshal(defs, &list) == nil {
			before, _ := json.Marshal(list)
			out := cleanMcpServers(list)
			after, _ := json.Marshal(list)
			if string(before) != string(after) {
				t.Fatal("cleanMcpServers changed its input")
			}
			if len(out.Items) > MaxMcpServers || len(out.Items)+out.More != len(list) || out.More < 0 {
				t.Fatalf("%d items, more %d, of %d", len(out.Items), out.More, len(list))
			}
			total := 0
			for _, s := range out.Items {
				total += checkMcpServer(t, s)
			}
			if total > MaxMcpText {
				t.Fatalf("the list has %d bytes of text", total)
			}
		}
	})
}

// checkSandboxMcp checks a clean MCP state against its input.
func checkSandboxMcp(t *testing.T, in *api.SandboxMcp, out *SandboxMcp) {
	t.Helper()
	if out == nil || out.Servers == nil || out.Tools == nil {
		t.Fatal("the clean state has nil lists")
	}
	if in == nil {
		if !reflect.DeepEqual(out, &SandboxMcp{Servers: []McpStatus{}, Tools: []McpTool{}}) {
			t.Fatalf("cleanSandboxMcp(nil) = %+v", out)
		}
		return
	}
	if len(out.Servers) > MaxMcpStatus || len(out.Servers)+out.MoreServers != len(in.Servers) {
		t.Fatalf("%d servers, more %d, of %d", len(out.Servers), out.MoreServers, len(in.Servers))
	}
	total := mcpTextLen(t, "gateway URL", out.GatewayURL, maxMcpItem)
	for _, s := range out.Servers {
		total += mcpTextLen(t, "name", s.Name, maxMcpWord+3)
		total += mcpTextLen(t, "scope", s.Scope, maxMcpShortTxt)
		total += mcpTextLen(t, "transport", s.Transport, maxMcpWord)
		total += mcpTextLen(t, "state", s.State, maxMcpWord)
		total += mcpTextLen(t, "helper", s.Helper, maxMcpShortTxt)
		total += mcpTextLen(t, "error", s.Error, maxMcpError)
		checkText(t, "last call", s.LastCallAt)
		if s.Tools < 0 {
			t.Fatalf("tools %d", s.Tools)
		}
	}
	if (in.Tools != nil) != out.ToolsListed {
		t.Fatalf("tools listed %v", out.ToolsListed)
	}
	n := 0
	if in.Tools != nil {
		n = len(*in.Tools)
	}
	if len(out.Tools) > MaxMcpTools || len(out.Tools)+out.MoreTools != n {
		t.Fatalf("%d tools, more %d, of %d", len(out.Tools), out.MoreTools, n)
	}
	for _, tl := range out.Tools {
		total += mcpTextLen(t, "tool name", tl.Name, maxMcpShortTxt)
		total += mcpTextLen(t, "tool server", tl.Server, maxMcpShortTxt)
		total += mcpTextLen(t, "upstream name", tl.UpstreamName, maxMcpShortTxt)
		total += mcpTextLen(t, "description", tl.Description, MaxMcpDescription)
	}
	if total > MaxMcpText {
		t.Fatalf("the state has %d bytes of text", total)
	}
}

// checkMcpServer checks the text of a clean definition and returns its
// size.
func checkMcpServer(t *testing.T, s McpServer) int {
	t.Helper()
	total := 0
	for _, f := range []struct {
		what string
		v    string
		max  int
	}{
		{"name", s.Name, maxMcpWord + 3}, {"scope", s.Scope, maxMcpShortTxt}, {"source", s.Source, maxMcpWord},
		{"transport", s.Transport, maxMcpWord}, {"url", s.URL, 2048}, {"image", s.Image, maxMcpItem},
		{"auth secret", s.AuthSecret, maxMcpShortTxt}, {"auth kind", s.AuthKind, maxMcpWord},
		{"auth header", s.AuthHeader, maxMcpShortTxt}, {"client ID", s.ClientID, 2048},
		{"auth state", s.AuthState, maxMcpWord}, {"tool prefix", s.ToolPrefix, maxMcpShortTxt},
	} {
		total += mcpTextLen(t, f.what, f.v, f.max)
	}
	checkText(t, "created", s.CreatedAt)
	for _, l := range []struct {
		what  string
		items []string
		max   int
	}{
		{"command", s.Command, maxMcpArg}, {"headers", s.Headers, maxMcpShortTxt}, {"env", s.Env, maxMcpShortTxt},
		{"secrets", s.Secrets, maxMcpShortTxt * 2}, {"network", s.NetworkAllow, maxMcpShortTxt},
		{"scopes", s.Scopes, maxMcpShortTxt}, {"allow", s.ToolsAllow, maxMcpShortTxt}, {"deny", s.ToolsDeny, maxMcpShortTxt},
		{"agents", s.Agents, maxMcpShortTxt}, {"forward", s.Forward, maxMcpWord},
	} {
		if l.items == nil || len(l.items) > maxMcpList {
			t.Fatalf("%s has %d items (nil %v)", l.what, len(l.items), l.items == nil)
		}
		for _, v := range l.items {
			if v == "" {
				t.Fatalf("%s has an empty item", l.what)
			}
			total += mcpTextLen(t, l.what, v, l.max)
		}
	}
	if s.TimeoutSeconds < 0 {
		t.Fatalf("timeout %d", s.TimeoutSeconds)
	}
	return total
}

// mcpTextLen checks one clean text and returns its size.
func mcpTextLen(t *testing.T, what, s string, max int) int {
	t.Helper()
	checkText(t, what, s)
	if len(s) > max+3 {
		t.Fatalf("%s has %d bytes, more than %d", what, len(s), max)
	}
	return len(s)
}
