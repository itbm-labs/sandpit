//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of the MCP gateway. A guest program (testdata/mcpclient) acts
// as the agent: it reads MCP_GATEWAY_URL and MCP_SENTINEL_TOKEN_NAME and
// talks to the gateway with the go-sdk. The remote server is a go-sdk
// server on the FakeNet (fakemcp_test.go), and the local server is a
// stdio program (testdata/fakemcp) in a helper sandbox.

// mcpClientGuest is the path of mcpclient in a sandbox.
const mcpClientGuest = "/tmp/mcpclient"

// mcpTimeout is the longest time for a state of the MCP gateway, for
// example a helper sandbox that starts.
const mcpTimeout = 3 * time.Minute

// mcpOut is the JSON line of mcpclient.
type mcpOut struct {
	Tools       []string          `json:"tools"`
	Text        string            `json:"text"`
	IsError     bool              `json:"is_error"`
	Code        int64             `json:"code"`
	Status      int               `json:"status"`
	Steps       map[string]string `json:"steps"`
	Samples     int               `json:"samples"`
	ListChanged bool              `json:"list_changed"`
	Error       string            `json:"error"`
}

// copyMCPClient copies mcpclient into the sandbox.
func (d *Daemon) copyMCPClient(t testing.TB, sandbox string) {
	t.Helper()
	d.MustRun(t, "cp", staticProgram(t, "mcpclient"), sandbox+":"+mcpClientGuest)
}

// mcpClient runs mcpclient in the sandbox with args, and returns its JSON
// line. Exit code 1 (no answer) is not a failure of the test: the caller
// checks Error.
func (d *Daemon) mcpClient(t testing.TB, sandbox string, args ...string) mcpOut {
	t.Helper()
	r := d.RunWith(t, RunOptions{Timeout: mcpTimeout + time.Minute}, append([]string{"exec", sandbox, "--", mcpClientGuest}, args...)...)
	return parseMCPOut(t, r)
}

// mcpClientSh runs a shell script that runs mcpclient (as $C) in the
// sandbox, so that an argument can use a guest variable.
func (d *Daemon) mcpClientSh(t testing.TB, sandbox, script string) mcpOut {
	t.Helper()
	r := d.RunWith(t, RunOptions{Timeout: mcpTimeout + time.Minute}, "exec", sandbox, "--", "sh", "-c", "C="+mcpClientGuest+"; "+script)
	return parseMCPOut(t, r)
}

func parseMCPOut(t testing.TB, r Result) mcpOut {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(r.Stdout), "\n")
	var out mcpOut
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &out); err != nil || (r.Code != 0 && r.Code != 1) {
		t.Fatalf("mcpclient: %v\n%s", err, r)
	}
	return out
}

// mustMCP fails the test when mcpclient got no answer.
func mustMCP(t testing.TB, what string, out mcpOut) mcpOut {
	t.Helper()
	if out.Error != "" {
		t.Fatalf("%s: %s (code %d)", what, out.Error, out.Code)
	}
	return out
}

// mcpState returns the MCP state of the sandbox (sandpit mcp status).
func (d *Daemon) mcpState(t testing.TB, sandbox string) api.SandboxMcp {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "mcp", "status", sandbox)
	var m api.SandboxMcp
	if err := json.Unmarshal([]byte(r.Stdout), &m); err != nil {
		t.Fatalf("read the output of mcp status: %v\n%s", err, r)
	}
	return m
}

// mcpServerState returns the state of one server of mcp status, or nil.
func mcpServerState(m api.SandboxMcp, name string) *api.McpServerStatus {
	for i := range m.Servers {
		if m.Servers[i].Name == name {
			return &m.Servers[i]
		}
	}
	return nil
}

// waitMCPState waits until the server of the sandbox has the state want.
func (d *Daemon) waitMCPState(t testing.TB, sandbox, server string, want api.McpServerStatusState) api.McpServerStatus {
	t.Helper()
	var got api.McpServerStatus
	Poll(t, mcpTimeout, fmt.Sprintf("the MCP server %s of %s is %s", server, sandbox, want), func() error {
		s := mcpServerState(d.mcpState(t, sandbox), server)
		if s == nil {
			return fmt.Errorf("mcp status has no server %s", server)
		}
		got = *s
		if s.State != want {
			return fmt.Errorf("the state is %s (%s)", s.State, str(s.Error))
		}
		return nil
	})
	return got
}

// waitMCPUsable waits until the gateway can use the server of the sandbox:
// the state is ready, or stopped (the gateway connects at the next
// request).
func (d *Daemon) waitMCPUsable(t testing.TB, sandbox, server string) {
	t.Helper()
	Poll(t, mcpTimeout, fmt.Sprintf("the gateway of %s can use the MCP server %s", sandbox, server), func() error {
		s := mcpServerState(d.mcpState(t, sandbox), server)
		if s == nil {
			return fmt.Errorf("mcp status has no server %s", server)
		}
		if s.State != api.McpServerStatusStateReady && s.State != api.McpServerStatusStateStopped {
			return fmt.Errorf("the state is %s (%s)", s.State, str(s.Error))
		}
		return nil
	})
}

// mcpRecord selects the MCP records of the policy log. Empty fields match
// all.
type mcpRecord struct {
	Server, Tool, Method, Decision, RuleID, Kind, Host string
}

func (m mcpRecord) match(r api.NetworkRecord) bool {
	return r.PathType == api.PathType("mcp") &&
		(m.Server == "" || str(r.McpServer) == m.Server) &&
		(m.Tool == "" || str(r.McpTool) == m.Tool) &&
		(m.Method == "" || str(r.McpMethod) == m.Method) &&
		(m.Decision == "" || string(r.Decision) == m.Decision) &&
		(m.RuleID == "" || r.RuleId == m.RuleID) &&
		(m.Kind == "" || str(r.Kind) == m.Kind) &&
		(m.Host == "" || r.Host == m.Host)
}

// waitMCPRecord waits until the policy log of the sandbox has an MCP
// record that matches, and returns it.
func (d *Daemon) waitMCPRecord(t testing.TB, sandbox string, m mcpRecord) api.NetworkRecord {
	t.Helper()
	var found api.NetworkRecord
	var recs []api.NetworkRecord
	err := PollErr(recordTimeout, func() error {
		recs = d.policyLog(t, "--sandbox", sandbox)
		for _, r := range recs {
			if m.match(r) {
				found = r
				return nil
			}
		}
		return fmt.Errorf("no record yet")
	})
	if err != nil {
		var b strings.Builder
		for _, r := range recs {
			fmt.Fprintf(&b, "  %s %s %s:%d %s %s server=%s method=%s tool=%s kind=%s\n", r.Sandbox, r.Decision, r.Host, r.Port,
				r.PathType, r.RuleId, str(r.McpServer), str(r.McpMethod), str(r.McpTool), str(r.Kind))
		}
		t.Fatalf("the policy log of %s has no MCP record %+v after %v; records:\n%s", sandbox, m, recordTimeout, b.String())
	}
	return found
}

// mcpNetDaemon returns a daemon with a FakeNet that serves the remote MCP
// server of the tests at fakeMCPURL.
func mcpNetDaemon(t *testing.T) (*Daemon, *FakeNet, *fakeMCPUpstream) {
	t.Helper()
	d, f := netDaemon(t, nil)
	up := newFakeMCPUpstream()
	f.Handle(fakeMCPHost, up)
	return d, f, up
}

// mcpSandbox makes a mountless shell sandbox with mcpclient.
func (d *Daemon) mcpSandbox(t *testing.T, extra ...string) api.Sandbox {
	t.Helper()
	sb := d.CreateShell(t, "", extra...)
	d.copyMCPClient(t, sb.Name)
	return sb
}

// TestMCPGatewayRemote checks a remote server through the gateway with a
// real guest program: the tool list and a call, the credential that only
// the host adds, the records of the calls, mcp status and mcp tools, the
// policy that still denies a direct request of the guest to the server,
// the gateway entry in the configuration of a real agent, and no secret in
// the logs.
func TestMCPGatewayRemote(t *testing.T) {
	d, f, up := mcpNetDaemon(t)
	events := collectEvents(t, d, "alert", "mcp.server")
	key := fakeSecret("e2e-mcp-key-")
	d.setCustom(t, "fake-key", key, "--host", fakeMCPHost)
	add := d.MustRun(t, "mcp", "add", "fake", fakeMCPURL, "--auth-secret", "fake-key")
	if !strings.Contains(add.Stdout, "MCP server fake is added for global.") {
		t.Errorf("mcp add does not tell that it added the server:\n%s", add)
	}
	sb := d.mcpSandbox(t)

	t.Run("list", func(t *testing.T) {
		out := mustMCP(t, "list", d.mcpClient(t, sb.Name, "list"))
		for _, want := range []string{"echo", "whoami"} {
			if !slices.Contains(out.Tools, want) {
				t.Errorf("the tools of /mcp are %v, want %s", out.Tools, want)
			}
		}
		out = mustMCP(t, "list /mcp/fake", d.mcpClient(t, sb.Name, "-server", "fake", "list"))
		if !slices.Contains(out.Tools, "echo") {
			t.Errorf("the tools of /mcp/fake are %v", out.Tools)
		}
	})

	t.Run("call", func(t *testing.T) {
		out := mustMCP(t, "call echo", d.mcpClient(t, sb.Name, "call", "echo", `{"text":"hello from the guest"}`))
		if out.Text != "hello from the guest" || out.IsError {
			t.Errorf("echo = %+v", out)
		}
		if !slices.Contains(up.echoed(), "hello from the guest") {
			t.Errorf("the server did not get the call: %v", up.echoed())
		}
		rec := d.waitMCPRecord(t, sb.Name, mcpRecord{Server: "global/fake", Tool: "echo", Method: "tools/call", Decision: "allow"})
		if rec.Host != fakeMCPHost || rec.Port != 443 || rec.RuleId != "mcp:global/fake" || str(rec.Kind) != "mcp-call" {
			t.Errorf("the record of the call: host %s:%d, rule %s, kind %s", rec.Host, rec.Port, rec.RuleId, str(rec.Kind))
		}
		// The TOOL column of the policy log.
		if out := d.MustRun(t, "policy", "log", "--sandbox", sb.Name).Stdout; !strings.Contains(out, "global/fake:echo") {
			t.Errorf("policy log does not show the tool global/fake:echo:\n%s", out)
		}
	})

	t.Run("credential on the host only", func(t *testing.T) {
		before := len(f.RequestsTo(fakeMCPHost))
		out := mustMCP(t, "call whoami", d.mcpClient(t, sb.Name, "call", "whoami"))
		if strings.Contains(out.Text, key) {
			t.Fatalf("the guest got the value of the secret from the result")
		}
		if out.Text != "auth: [redacted]" && out.Text != "auth: Bearer [redacted]" {
			t.Errorf("whoami in the guest = %q, want the value as [redacted]", out.Text)
		}
		var seen bool
		for _, r := range f.RequestsTo(fakeMCPHost)[before:] {
			if r.Method == http.MethodPost && r.Header.Get("Authorization") == "Bearer "+key {
				seen = true
			}
		}
		if !seen {
			t.Errorf("the server did not get the value of the secret in Authorization")
		}
		if env := d.Sh(t, sb.Name, "env"); strings.Contains(env, key) {
			t.Errorf("the environment of the guest has the value of the secret")
		}
		// The gateway removed the value from the result, so it sends an
		// alert.
		Poll(t, recordTimeout, "a credential-misuse alert for the result of whoami", func() error {
			evs, _ := events.events()
			for _, ev := range evs {
				det, _ := ev.Data["details"].(map[string]any)
				if ev.Type == "alert" && ev.Data["kind"] == "credential-misuse" && det["mcp_server"] == "global/fake" {
					return nil
				}
			}
			return fmt.Errorf("no alert yet")
		})
	})

	t.Run("status and tools", func(t *testing.T) {
		m := d.mcpState(t, sb.Name)
		if !m.Enabled || m.GatewayUrl != "http://mcp.sandpit.internal:8811/mcp" {
			t.Errorf("mcp status: enabled %v, gateway %s", m.Enabled, m.GatewayUrl)
		}
		s := d.waitMCPState(t, sb.Name, "fake", api.McpServerStatusStateReady)
		if s.Scope != "global" || s.Transport != api.McpTransport("http") || s.Tools < 2 || s.LastCallAt == nil {
			t.Errorf("mcp status of fake: %+v", s)
		}
		var tools []api.McpTool
		r := d.MustRun(t, "--format", "json", "mcp", "tools", sb.Name, "--server", "fake")
		if err := json.Unmarshal([]byte(r.Stdout), &tools); err != nil {
			t.Fatalf("read mcp tools: %v\n%s", err, r)
		}
		var found bool
		for _, tl := range tools {
			if tl.Name == "echo" && tl.Server == "global/fake" && tl.Allowed && str(tl.Description) == "Give back the text." {
				found = true
			}
		}
		if !found {
			t.Errorf("mcp tools --format json has no allowed tool echo of global/fake: %+v", tools)
		}
		if out := d.MustRun(t, "inspect", sb.Name).Stdout; !strings.Contains(out, "MCP gateway:") || !strings.Contains(out, "fake ready") {
			t.Errorf("inspect does not show the MCP gateway with the server:\n%s", out)
		}
	})

	t.Run("direct request denied", func(t *testing.T) {
		// The definition allows the gateway to connect to the server. It
		// does not allow the guest to connect to it.
		d.wantStatus(t, sb.Name, fetch{URL: fakeMCPURL}, http.StatusForbidden)
		if res := d.checkPolicy(t, fakeMCPHost+":443", "--sandbox", sb.Name); res.Decision != "deny" {
			t.Errorf("policy check for the server host: %+v", res)
		}
	})

	t.Run("agent configuration", func(t *testing.T) {
		// The guest agent writes the gateway entry into the configuration
		// of a real agent, with the URL and the token of the sandbox.
		name := UniqueName("claude")
		d.Create(t, "claude", "--name", name, "--mode", "mountless")
		script := `f="$HOME/.claude.json"
[ -f "$f" ] || { echo "no file"; exit 1; }
grep -q '"mcp-gateway"' "$f" || { echo "no entry"; exit 1; }
grep -qF "$MCP_GATEWAY_URL" "$f" || { echo "no URL"; exit 1; }
grep -qF "Bearer $MCP_SENTINEL_TOKEN_NAME" "$f" || { echo "no token"; exit 1; }
[ "$(stat -c %a "$f")" = 600 ] || { echo "mode $(stat -c %a "$f")"; exit 1; }
echo ok`
		var last Result
		Poll(t, time.Minute, "the gateway entry in the configuration of Claude Code", func() error {
			last = d.Exec(t, name, "sh", "-c", script)
			if strings.TrimSpace(last.Stdout) != "ok" {
				return fmt.Errorf("%s", strings.TrimSpace(last.Stdout))
			}
			return nil
		})
		d.copyMCPClient(t, name)
		if out := mustMCP(t, "list in the claude sandbox", d.mcpClient(t, name, "list")); !slices.Contains(out.Tools, "echo") {
			t.Errorf("the tools in the claude sandbox are %v", out.Tools)
		}
		// The token of one sandbox does not work in another sandbox.
		other := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$MCP_SENTINEL_TOKEN_NAME"`))
		if out := mustMCP(t, "status with the token of another sandbox", d.mcpClient(t, sb.Name, "-bearer", other, "status")); out.Status != http.StatusUnauthorized {
			t.Errorf("the token of another sandbox gets HTTP %d, want 401", out.Status)
		}
	})

	t.Run("no secret in logs", func(t *testing.T) {
		check := func(what, s string) {
			t.Helper()
			if strings.Contains(s, key) {
				t.Errorf("%s has the value of the secret", what)
			}
		}
		check("the daemon log", readFile(t, d.LogPath))
		check("the audit log", readFile(t, d.Paths.AuditLog()))
		check("policy log --format json", d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout)
		check("mcp inspect", d.MustRun(t, "--format", "json", "mcp", "inspect", "fake").Stdout)
		check("mcp status", d.MustRun(t, "--format", "json", "mcp", "status", sb.Name).Stdout)
		_, raw := events.events()
		check("the events", strings.Join(raw, "\n"))
		// The records hold no argument and no result.
		if out := d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout; strings.Contains(out, "hello from the guest") {
			t.Errorf("the policy log has an argument of a tool call")
		}
	})
}

// TestMCPGatewayFilterAndAuth checks the tool filter of a definition, the
// token of the gateway, and a server that waits for approval.
func TestMCPGatewayFilterAndAuth(t *testing.T) {
	d, _, up := mcpNetDaemon(t)
	d.MustRun(t, "mcp", "add", "fake", fakeMCPURL, "--deny-tool", "who*")
	sb := d.mcpSandbox(t)

	t.Run("tool filter", func(t *testing.T) {
		out := mustMCP(t, "list", d.mcpClient(t, sb.Name, "-server", "fake", "list"))
		if !slices.Contains(out.Tools, "echo") || slices.Contains(out.Tools, "whoami") {
			t.Errorf("the tools with --deny-tool who* are %v", out.Tools)
		}
		out = d.mcpClient(t, sb.Name, "-server", "fake", "call", "whoami")
		if out.Error == "" || out.Code != -32602 || !strings.Contains(out.Error, "blocked by the tool filter") {
			t.Errorf("call of a denied tool: %+v", out)
		}
		d.waitMCPRecord(t, sb.Name, mcpRecord{Server: "global/fake", Tool: "whoami", Decision: "deny", RuleID: "mcp:tool-denied"})
		var tools []api.McpTool
		r := d.MustRun(t, "--format", "json", "mcp", "tools", sb.Name)
		if err := json.Unmarshal([]byte(r.Stdout), &tools); err != nil {
			t.Fatalf("read mcp tools: %v\n%s", err, r)
		}
		for _, tl := range tools {
			if tl.Name == "whoami" && tl.Allowed {
				t.Errorf("mcp tools shows the denied tool whoami as allowed")
			}
		}
		if out := d.MustRun(t, "mcp", "tools", sb.Name).Stdout; !strings.Contains(out, "ALLOWED") {
			t.Errorf("mcp tools has no column ALLOWED:\n%s", out)
		}
	})

	t.Run("token", func(t *testing.T) {
		if out := mustMCP(t, "status", d.mcpClient(t, sb.Name, "status")); out.Status != http.StatusOK {
			t.Errorf("initialize with the token of the sandbox: HTTP %d", out.Status)
		}
		if out := mustMCP(t, "status with no token", d.mcpClient(t, sb.Name, "-no-token", "status")); out.Status != http.StatusUnauthorized {
			t.Errorf("initialize with no token: HTTP %d, want 401", out.Status)
		}
		bad := "sandpit-mcp-" + strings.Repeat("0", 32)
		if out := mustMCP(t, "status with a bad token", d.mcpClient(t, sb.Name, "-bearer", bad, "status")); out.Status != http.StatusUnauthorized {
			t.Errorf("initialize with a bad token: HTTP %d, want 401", out.Status)
		}
		// An unknown server.
		if out := mustMCP(t, "status of an unknown server", d.mcpClient(t, sb.Name, "-server", "nothere", "status")); out.Status != http.StatusNotFound {
			t.Errorf("initialize on the route of an unknown server: HTTP %d, want 404", out.Status)
		}
	})

	t.Run("not approved", func(t *testing.T) {
		d.MustRun(t, "mcp", "add", "gated", fakeMCPURL, "--prefix", "g_")
		if out := mustMCP(t, "list gated", d.mcpClient(t, sb.Name, "-server", "gated", "list")); !slices.Contains(out.Tools, "g_echo") {
			t.Fatalf("the tools of gated are %v", out.Tools)
		}
		// A new forward value needs a new approval.
		r := d.MustRun(t, "mcp", "add", "gated", fakeMCPURL, "--prefix", "g_", "--forward", "sampling", "--replace")
		if !strings.Contains(r.Stderr, "waits for an approval") {
			t.Errorf("mcp add --replace with a new forward does not tell about the approval:\n%s", r)
		}
		d.waitMCPState(t, sb.Name, "gated", api.McpServerStatusStateNeedsApproval)
		if out := mustMCP(t, "status of gated", d.mcpClient(t, sb.Name, "-server", "gated", "status")); out.Status != http.StatusForbidden {
			t.Errorf("initialize on the route of a server that waits for approval: HTTP %d, want 403", out.Status)
		}
		d.waitMCPRecord(t, sb.Name, mcpRecord{Server: "global/gated", Decision: "deny", RuleID: "mcp:not-approved"})
		echoes := len(up.echoed())
		out := d.mcpClient(t, sb.Name, "call", "g_echo", `{"text":"not approved"}`)
		if out.Error == "" || len(up.echoed()) != echoes {
			t.Errorf("a call of a tool of a server that waits for approval: %+v", out)
		}
		// approve needs --yes with no terminal.
		if r := d.Run(t, "--no-input", "mcp", "approve", "gated"); r.Code == 0 {
			t.Errorf("mcp approve with --no-input and no --yes: %s", r)
		}
		d.MustRun(t, "mcp", "approve", "gated", "--yes")
		d.waitMCPUsable(t, sb.Name, "gated")
		if out := mustMCP(t, "call after the approval", d.mcpClient(t, sb.Name, "-server", "gated", "call", "g_echo", `{"text":"approved"}`)); out.Text != "approved" {
			t.Errorf("g_echo after the approval = %+v", out)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		d.MustRun(t, "mcp", "disable", "gated")
		if out := mustMCP(t, "status of a disabled server", d.mcpClient(t, sb.Name, "-server", "gated", "status")); out.Status != http.StatusNotFound {
			t.Errorf("initialize on the route of a disabled server: HTTP %d, want 404", out.Status)
		}
		d.waitMCPState(t, sb.Name, "gated", api.McpServerStatusStateDisabled)
		d.MustRun(t, "mcp", "enable", "gated")
		d.waitMCPUsable(t, sb.Name, "gated")
		if out := mustMCP(t, "list after enable", d.mcpClient(t, sb.Name, "-server", "gated", "list")); !slices.Contains(out.Tools, "g_echo") {
			t.Errorf("the tools of gated after enable are %v", out.Tools)
		}
	})

	t.Run("no gateway", func(t *testing.T) {
		// A sandbox with --no-mcp has no gateway and no variables.
		other := d.CreateShell(t, "", "--no-mcp")
		if env := d.Sh(t, other.Name, "env"); strings.Contains(env, "MCP_GATEWAY_URL") || strings.Contains(env, "MCP_SENTINEL_TOKEN_NAME") {
			t.Errorf("a sandbox with --no-mcp has the variables of the gateway")
		}
		if m := d.mcpState(t, other.Name); m.Enabled {
			t.Errorf("mcp status of a sandbox with --no-mcp: the gateway is on")
		}
	})
}

// TestMCPPolicyMisuse checks that a placeholder of a secret in a tool
// argument does not get to a server outside the binding of the secret.
func TestMCPPolicyMisuse(t *testing.T) {
	d, f, up := mcpNetDaemon(t)
	events := collectEvents(t, d, "alert")
	real := fakeSecret("e2e-mcp-misuse-")
	d.setCustom(t, "tok", real, "--host", "example.com", "--env", "TOK")
	d.MustRun(t, "mcp", "add", "fake", fakeMCPURL)
	sb := d.mcpSandbox(t)
	ph := strings.TrimSpace(d.Sh(t, sb.Name, `printf '%s' "$TOK"`))
	if !customPlaceholderRE.MatchString(ph) {
		t.Fatalf("TOK in the guest is %q, want a placeholder", ph)
	}

	// A call with no secret works.
	if out := mustMCP(t, "echo", d.mcpClient(t, sb.Name, "call", "echo", `{"text":"plain"}`)); out.Text != "plain" {
		t.Fatalf("echo = %+v", out)
	}
	before := len(f.RequestsTo(fakeMCPHost))
	out := d.mcpClientSh(t, sb.Name, `"$C" call echo "{\"text\":\"key $TOK\"}"`)
	if out.Error == "" && !out.IsError {
		t.Errorf("a call with a placeholder in an argument got a result: %+v", out)
	}
	if strings.Contains(out.Text+out.Error, real) {
		t.Errorf("the guest got the value of the secret")
	}
	for _, r := range f.RequestsTo(fakeMCPHost)[before:] {
		if strings.Contains(r.Body, ph) || strings.Contains(r.Body, real) {
			t.Errorf("the server got the secret in a request body")
		}
	}
	for _, e := range up.echoed() {
		if strings.Contains(e, ph) || strings.Contains(e, real) {
			t.Errorf("the server got the secret in a call")
		}
	}
	rec := d.waitMCPRecord(t, sb.Name, mcpRecord{Server: "global/fake", Kind: "credential-misuse", Decision: "deny"})
	if rec.Host != fakeMCPHost || str(rec.McpTool) != "echo" {
		t.Errorf("the misuse record: host %s, tool %s", rec.Host, str(rec.McpTool))
	}
	if strings.Contains(str(rec.Reason), ph) || strings.Contains(str(rec.Reason), real) {
		t.Errorf("the reason of the misuse record has the secret")
	}
	Poll(t, recordTimeout, "a credential-misuse alert for the MCP call", func() error {
		evs, _ := events.events()
		for _, ev := range evs {
			det, _ := ev.Data["details"].(map[string]any)
			if ev.Type == "alert" && ev.Data["kind"] == "credential-misuse" && det["mcp_server"] == "global/fake" && det["service"] == "tok" {
				return nil
			}
		}
		return fmt.Errorf("no alert yet")
	})
	// The server still works for calls with no secret.
	if out := mustMCP(t, "echo after the block", d.mcpClient(t, sb.Name, "call", "echo", `{"text":"again"}`)); out.Text != "again" {
		t.Errorf("echo after the block = %+v", out)
	}
	if out := d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout; strings.Contains(out, real) || strings.Contains(out, ph) {
		t.Errorf("the policy log has the secret or its placeholder")
	}
}

// TestMCPGatewayStateful checks a guest session through the gateway: the
// roots of the guest, the list-changed notifications of the server, and
// sampling only for a definition with forward. A change of forward needs a
// new approval, and the gateway stops the server until then.
func TestMCPGatewayStateful(t *testing.T) {
	d, _, up := mcpNetDaemon(t)
	d.MustRun(t, "mcp", "add", "fwd", fakeMCPURL, "--forward", "sampling")
	d.MustRun(t, "mcp", "add", "plain", fakeMCPURL)
	sb := d.mcpSandbox(t)

	session := func(t *testing.T, server string) mcpOut {
		t.Helper()
		return mustMCP(t, "session on "+server, d.mcpClient(t, sb.Name, "-server", server, "session"))
	}

	t.Run("forward", func(t *testing.T) {
		before := up.rootsChanges()
		out := session(t, "fwd")
		if got := out.Steps["roots"]; got != "file:///workspace" {
			t.Errorf("roots = %q", got)
		}
		if got := out.Steps["sample"]; got != "model said hello" || out.Samples != 1 {
			t.Errorf("sample with forward = %q, samples %d", got, out.Samples)
		}
		if got := out.Steps["roots-changed"]; got != "file:///other,file:///workspace" && got != "file:///workspace,file:///other" {
			t.Errorf("roots after the change = %q", got)
		}
		if up.rootsChanges() <= before {
			t.Errorf("the server got no roots/list_changed")
		}
		if out.Steps["grow"] != "grew" || !out.ListChanged {
			t.Errorf("grow = %q, list changed %v", out.Steps["grow"], out.ListChanged)
		}
		if !slices.Contains(out.Tools, "grown") || slices.Contains(out.Tools, "sandpit-list-changed") {
			t.Errorf("the tools after the change = %v", out.Tools)
		}
		rec := d.waitMCPRecord(t, sb.Name, mcpRecord{Server: "global/fwd", Method: "sampling/createMessage", Decision: "allow"})
		if rec.Host != fakeMCPHost {
			t.Errorf("the record of the sampling request: host %s", rec.Host)
		}
	})

	t.Run("no forward", func(t *testing.T) {
		out := session(t, "plain")
		if got := out.Steps["sample"]; got != "error -32601" || out.Samples != 0 {
			t.Errorf("sample with no forward = %q, samples %d", got, out.Samples)
		}
		// Roots and list changes need no forward.
		if got := out.Steps["roots"]; got != "file:///workspace" {
			t.Errorf("roots with no forward = %q", got)
		}
		if !out.ListChanged {
			t.Errorf("the session with no forward got no tools/list_changed")
		}
		d.waitMCPRecord(t, sb.Name, mcpRecord{Server: "global/plain", Method: "sampling/createMessage", Decision: "deny"})
	})

	t.Run("forward change loses the approval", func(t *testing.T) {
		d.MustRun(t, "mcp", "add", "fwd", fakeMCPURL, "--forward", "sampling,elicitation", "--replace")
		d.waitMCPState(t, sb.Name, "fwd", api.McpServerStatusStateNeedsApproval)
		out := d.mcpClient(t, sb.Name, "-server", "fwd", "session")
		if out.Error == "" || out.Samples != 0 {
			t.Errorf("a session on a server that waits for approval: %+v", out)
		}
		d.waitMCPRecord(t, sb.Name, mcpRecord{Server: "global/fwd", Decision: "deny", RuleID: "mcp:not-approved"})
		if r := d.MustRun(t, "mcp", "ls"); !strings.Contains(r.Stdout, "fwd") {
			t.Errorf("mcp ls does not show fwd:\n%s", r)
		}
		d.MustRun(t, "mcp", "approve", "fwd", "--yes")
		d.waitMCPUsable(t, sb.Name, "fwd")
		out = session(t, "fwd")
		if got := out.Steps["sample"]; got != "model said hello" || out.Samples != 1 {
			t.Errorf("sample after the approval = %q, samples %d", got, out.Samples)
		}
	})

	t.Run("no bodies in records", func(t *testing.T) {
		out := d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout
		for _, bad := range []string{"model said", "Say hello", "file:///workspace", "file:///other"} {
			if strings.Contains(out, bad) {
				t.Errorf("the policy log has %q", bad)
			}
		}
	})
}

// fakeMCPImage writes an image with the test template and the program
// testdata/fakemcp at /usr/local/bin/fakemcp to a new OCI layout, and
// returns its reference.
func fakeMCPImage(t *testing.T, d *Daemon) string {
	t.Helper()
	bin, err := os.ReadFile(staticProgram(t, "fakemcp"))
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(templateImage(t, d), testLayer(t, []layerFile{
		{name: "usr/local/bin/fakemcp", content: string(bin), mode: 0o755},
	}))
	if err != nil {
		t.Fatal(err)
	}
	return writeImageLayout(t, img, "1.0")
}

// writeImageLayout writes img to a new OCI layout under tag, and returns
// its reference.
func writeImageLayout(t *testing.T, img v1.Image, tag string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "image")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": tag})); err != nil {
		t.Fatal(err)
	}
	return "oci-layout:" + dir + ":" + tag
}

// TestMCPGatewayStdio checks a local server: the daemon runs the program
// in a helper sandbox with no workspace, the guest uses its tools through
// the gateway, and the helper goes away with its parent.
func TestMCPGatewayStdio(t *testing.T) {
	d := NewDaemon(t)
	ref := fakeMCPImage(t, d)
	d.PullTemplateRef(t, ref)
	d.MustRun(t, "mcp", "add", "files", "--image", ref, "--env", "E2E_MODE=helper", "--", "/usr/local/bin/fakemcp")
	sb := d.mcpSandbox(t)
	helper := sb.Name + "-mcp-files"

	out := mustMCP(t, "list", d.mcpClient(t, sb.Name, "-server", "files", "-want", "echo", "-wait", "3m", "list"))
	for _, want := range []string{"echo", "hostname", "env"} {
		if !slices.Contains(out.Tools, want) {
			t.Errorf("the tools of the stdio server are %v, want %s", out.Tools, want)
		}
	}
	st := d.waitMCPState(t, sb.Name, "files", api.McpServerStatusStateReady)
	if st.Transport != api.McpTransport("stdio") || str(st.Helper) != helper {
		t.Errorf("mcp status of files: transport %s, helper %q, want %q", st.Transport, str(st.Helper), helper)
	}

	t.Run("calls", func(t *testing.T) {
		if out := mustMCP(t, "echo", d.mcpClient(t, sb.Name, "call", "echo", `{"text":"from the helper"}`)); out.Text != "from the helper" {
			t.Errorf("echo = %+v", out)
		}
		if out := mustMCP(t, "env", d.mcpClient(t, sb.Name, "-server", "files", "call", "env", `{"name":"E2E_MODE"}`)); out.Text != "set, 6 bytes" {
			t.Errorf("env E2E_MODE in the helper = %+v", out)
		}
		rec := d.waitMCPRecord(t, sb.Name, mcpRecord{Server: "global/files", Tool: "echo", Decision: "allow"})
		if rec.Host != "stdio:"+helper {
			t.Errorf("the record of the stdio call has the host %q, want stdio:%s", rec.Host, helper)
		}
	})

	t.Run("helper sandbox", func(t *testing.T) {
		h := d.Inspect(t, helper)
		if h.Helper == nil || h.Helper.Parent != sb.Name || h.Helper.Server != "global/files" {
			t.Errorf("the helper field of %s: %+v", helper, h.Helper)
		}
		if h.Mode != api.WorkspaceMode("mountless") || str(h.Workspace) != "" {
			t.Errorf("the helper has the mode %s and the workspace %q, want mountless", h.Mode, str(h.Workspace))
		}
		labels := map[string]string{}
		if h.Labels != nil {
			labels = *h.Labels
		}
		if labels["sandpit.mcp.parent"] != sb.Name || labels["sandpit.mcp.server"] != "global/files" {
			t.Errorf("the labels of the helper: %v", labels)
		}
		// The guest program of the helper has the host name of the helper.
		if out := mustMCP(t, "hostname", d.mcpClient(t, sb.Name, "-server", "files", "call", "hostname")); out.Text == "" || out.Text == sb.Name {
			t.Errorf("hostname of the helper = %q", out.Text)
		}
		// ls lists the helper only with -a.
		if out := d.MustRun(t, "ls").Stdout; strings.Contains(out, helper) {
			t.Errorf("ls with no -a lists the helper:\n%s", out)
		}
		if out := d.MustRun(t, "ls", "-a").Stdout; !strings.Contains(out, "MCP helper") {
			t.Errorf("ls -a does not show the helper as MCP helper:\n%s", out)
		}
		if out := d.MustRun(t, "inspect", helper).Stdout; !strings.Contains(out, "MCP helper:") {
			t.Errorf("inspect of the helper has no MCP helper row:\n%s", out)
		}
	})

	t.Run("helper goes with the parent", func(t *testing.T) {
		d.MustRun(t, "rm", "-f", sb.Name)
		Poll(t, time.Minute, "the helper "+helper+" is removed", func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			list, err := d.Client().ListSandboxes(ctx, &api.ListSandboxesParams{Helpers: ptr(true)})
			if err != nil {
				return err
			}
			for _, s := range list {
				if s.Name == helper {
					return fmt.Errorf("the helper is %s", s.State)
				}
			}
			return nil
		})
	})
}
