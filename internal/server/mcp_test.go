package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/mcpgw"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// nopSandboxes is the sandbox manager of the MCP gateway in these tests.
// It knows no sandbox and starts no helper.
type nopSandboxes struct{}

func (nopSandboxes) Lookup(key string) (*sandbox.Sandbox, error) {
	return nil, &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no such sandbox: " + key}
}
func (nopSandboxes) List(context.Context, sandbox.ListFilter) []*sandbox.Sandbox { return nil }
func (nopSandboxes) Remove(context.Context, string, bool) (*sandbox.Operation, error) {
	return nil, nil
}
func (nopSandboxes) PullTemplate(context.Context, string) (*sandbox.Operation, error) {
	return nil, nil
}
func (nopSandboxes) EnsureHelper(context.Context, string, mcpdef.Server) (string, error) {
	return "", errors.New("no helper sandboxes in this test")
}
func (nopSandboxes) StartHelperProcess(context.Context, string, []string, map[string]string) (*sandbox.HelperProcess, error) {
	return nil, errors.New("no helper sandboxes in this test")
}
func (nopSandboxes) HelperName(parent, server string) string {
	_, name, ok := strings.Cut(server, "/")
	if !ok {
		name = server
	}
	return parent + "-mcp-" + name
}

// newMCPHarness returns a harness with a real MCP gateway, and the path of
// its MCP server file. The gateway uses the secret store of the harness.
func newMCPHarness(t *testing.T, opts ...harnessOpt) (*harness, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp.yaml")
	return newHarness(t, append([]harnessOpt{mcpOption(t, path)}, opts...)...), path
}

// mcpOption gives the server a real MCP gateway on the file path.
func mcpOption(t *testing.T, path string) harnessOpt {
	return func(o *Options) {
		defs, err := mcpdef.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		svc, err := mcpgw.NewService(mcpgw.ServiceOptions{Definitions: defs, Sandboxes: nopSandboxes{}, Secrets: o.Secrets,
			Settings: o.Settings.Get, Logger: o.Logger})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { svc.Close() })
		o.MCP = svc
		o.MCPLogins = svc
	}
}

// fakeMCP is an MCP gateway with a fixed state. err is the error of each
// change.
type fakeMCP struct {
	mu     sync.Mutex
	err    error
	status mcpgw.SandboxStatus
	calls  []statusCall
}

type statusCall struct {
	sb    mcpgw.Sandbox
	tools bool
}

func (f *fakeMCP) fail() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakeMCP) List(string, string) ([]mcpdef.Server, error) { return nil, f.fail() }
func (f *fakeMCP) Get(scope, name string) (mcpdef.Server, error) {
	if err := f.fail(); err != nil {
		return mcpdef.Server{}, err
	}
	return mcpdef.Server{}, fmt.Errorf("%w: %s/%s", mcpdef.ErrNotFound, scope, name)
}
func (f *fakeMCP) Put(srv mcpdef.Server) (mcpdef.Server, error) { return srv, f.fail() }
func (f *fakeMCP) Approve(scope, name string) (mcpdef.Server, error) {
	return mcpdef.Server{Scope: scope, Name: name}, f.fail()
}
func (f *fakeMCP) Remove(_ context.Context, scope, name string) (mcpdef.Server, error) {
	return mcpdef.Server{Scope: scope, Name: name}, f.fail()
}
func (f *fakeMCP) Count() int                               { return 3 }
func (f *fakeMCP) AuthStates(list []mcpdef.Server) []string { return make([]string, len(list)) }
func (f *fakeMCP) HelperName(parent, server string) string  { return "helper-" + parent + "-" + server }
func (f *fakeMCP) setErr(err error)                         { f.mu.Lock(); f.err = err; f.mu.Unlock() }
func (f *fakeMCP) setStatus(st mcpgw.SandboxStatus)         { f.mu.Lock(); f.status = st; f.mu.Unlock() }
func (f *fakeMCP) lastCalls() []statusCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}
func (f *fakeMCP) resetCalls() { f.mu.Lock(); f.calls = nil; f.mu.Unlock() }
func (f *fakeMCP) Status(_ context.Context, sb mcpgw.Sandbox, tools bool) mcpgw.SandboxStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, statusCall{sb, tools})
	return f.status
}

var _ MCPService = (*fakeMCP)(nil)

func TestMCPUnavailable(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/mcp/servers", nil},
		{"GET", "/v1/mcp/servers/global/github", nil},
		{"PUT", "/v1/mcp/servers/global/github", map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp"}},
		{"DELETE", "/v1/mcp/servers/global/github", nil},
		{"POST", "/v1/mcp/servers/global/github/approve", nil},
		{"GET", "/v1/sandboxes/box/mcp", nil},
	} {
		e := h.expectError(http.StatusServiceUnavailable, "unavailable", rt.method, rt.path, rt.body)
		if e.Message != "the MCP gateway of the daemon is not available" || !strings.Contains(deref(e.Hint), "sandpit daemon logs") {
			t.Errorf("%s %s: error %+v", rt.method, rt.path, e)
		}
	}
	// The system information has no MCP fields. The setting works.
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.Mcp != nil {
		t.Errorf("system info mcp %+v", info.Mcp)
	}
	var got api.DaemonSettings
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"mcp_gateway": false}, &got)
	if got.McpGateway == nil || *got.McpGateway || h.live.Get().MCPGatewayEnabled() {
		t.Errorf("settings %+v", got)
	}
}

func TestMCPServers(t *testing.T) {
	h, _ := newMCPHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude", State: sandbox.StateRunning})

	// A new definition is approved, and it has the source user.
	var got api.McpServer
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/global/github", map[string]any{
		"transport":       "http",
		"url":             "https://mcp.example.com/mcp",
		"headers":         map[string]string{"X-Team": "core"},
		"auth":            map[string]any{"secret": "gh-token"},
		"forward":         []string{"sampling"},
		"timeout_seconds": 30,
		"tools_deny":      []string{"delete_repo"},
	}, &got)
	if deref(got.Name) != "github" || deref(got.Scope) != "global" || deref(got.Source) != api.McpServerSourceUser ||
		!deref(got.Approved) || !deref(got.Enabled) || got.CreatedAt == nil || got.Transport != api.McpTransportHTTP ||
		deref(got.Url) != "https://mcp.example.com/mcp" || deref(got.TimeoutSeconds) != 30 ||
		got.Headers == nil || (*got.Headers)["X-Team"] != "core" || got.Auth == nil || deref(got.Auth.Secret) != "gh-token" ||
		deref(got.Auth.Kind) != api.McpAuthKindBearer || !slices.Equal(deref(got.ToolsDeny), []string{"delete_repo"}) ||
		!slices.Equal(deref(got.Forward), []api.McpForward{api.McpForwardSampling}) {
		t.Errorf("put %+v", got)
	}
	// The secret does not exist yet.
	if deref(got.AuthState) != api.McpServerAuthStateMissing {
		t.Errorf("auth state %v, want missing", deref(got.AuthState))
	}
	if err := h.sec.Set("global", "gh-token", []byte("value-that-stays-secret")); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusOK, "GET", "/v1/mcp/servers/global/github", nil, &got)
	if deref(got.AuthState) != api.McpServerAuthStateSecret {
		t.Errorf("auth state %v, want secret", deref(got.AuthState))
	}

	// A definition of the sandbox scope. sandbox:<name> is the same as
	// <name>.
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/sandbox:box/files", map[string]any{
		"transport": "stdio", "command": []string{"npx", "-y", "files"}, "image": "ghcr.io/example/node:1",
		"enabled": false,
	}, &got)
	if deref(got.Scope) != "box" || deref(got.Enabled) || deref(got.AuthState) != api.McpServerAuthStateNone ||
		!slices.Equal(deref(got.Command), []string{"npx", "-y", "files"}) {
		t.Errorf("put of a sandbox definition %+v", got)
	}

	// A PUT with the same Idempotency-Key gives the same answer.
	other := map[string]any{"transport": "sse", "url": "https://sse.example.com/sse"}
	r1, b1 := h.do("PUT", "/v1/mcp/servers/global/other", other, "Idempotency-Key", "mcp-put-1")
	r2, b2 := h.do("PUT", "/v1/mcp/servers/global/other", other, "Idempotency-Key", "mcp-put-1")
	if r1.StatusCode != http.StatusOK || r2.StatusCode != http.StatusOK || string(b1) != string(b2) {
		t.Errorf("idempotent put: %d %s, %d %s", r1.StatusCode, b1, r2.StatusCode, b2)
	}
	h.expect(http.StatusNoContent, "DELETE", "/v1/mcp/servers/global/other", nil, nil)

	names := func(list api.McpServerList) []string {
		var out []string
		for _, srv := range list.Items {
			out = append(out, deref(srv.Scope)+"/"+deref(srv.Name))
		}
		return out
	}
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"", []string{"global/github", "box/files"}},
		{"?scope=global", []string{"global/github"}},
		{"?scope=sandbox:box", []string{"box/files"}},
		{"?scope=other", nil},
		// The sandbox parameter takes the ID or the name.
		{"?sandbox=0123456789ab", []string{"box/files", "global/github"}},
		{"?sandbox=box&scope=global", []string{"global/github"}},
		{"?sandbox=nobox", []string{"global/github"}},
	} {
		var list api.McpServerList
		h.expect(http.StatusOK, "GET", "/v1/mcp/servers"+c.query, nil, &list)
		if !slices.Equal(names(list), c.want) {
			t.Errorf("list%s = %v, want %v", c.query, names(list), c.want)
		}
		if list.Items == nil {
			t.Errorf("list%s: items is null", c.query)
		}
	}

	// A change of forward needs a new approval.
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/global/github", map[string]any{
		"transport": "http", "url": "https://mcp.example.com/mcp", "auth": map[string]any{"secret": "gh-token"},
		"forward": []string{"sampling", "elicitation"},
	}, &got)
	if deref(got.Approved) {
		t.Errorf("a change of forward kept the approval: %+v", got)
	}

	// The state of the sandbox: no tools without the tools parameter, and
	// a status request does not start a server.
	var st api.SandboxMcp
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/mcp", nil, &st)
	if !st.Enabled || st.GatewayUrl != netconf.MCPURL || st.Tools != nil || len(st.Servers) != 2 {
		t.Fatalf("sandbox mcp %+v", st)
	}
	files, github := st.Servers[0], st.Servers[1]
	if files.Name != "files" || files.Scope != "box" || files.Transport != api.McpTransportStdio ||
		files.State != api.McpServerStatusStateDisabled || deref(files.Helper) != "box-mcp-files" {
		t.Errorf("files %+v", files)
	}
	if github.Name != "github" || github.State != api.McpServerStatusStateNeedsApproval || github.Helper != nil {
		t.Errorf("github %+v", github)
	}

	h.expect(http.StatusOK, "POST", "/v1/mcp/servers/global/github/approve", nil, &got)
	if !deref(got.Approved) || deref(got.AuthState) != api.McpServerAuthStateSecret {
		t.Errorf("approve %+v", got)
	}
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.Mcp == nil || !info.Mcp.Gateway || info.Mcp.Servers != 2 {
		t.Errorf("system info mcp %+v", info.Mcp)
	}

	h.expect(http.StatusNoContent, "DELETE", "/v1/mcp/servers/sandbox:box/files", nil, nil)
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/mcp/servers/box/files", nil)

	// No answer and no log line holds the value of a secret.
	if strings.Contains(string(h.allBodies()), "value-that-stays-secret") || strings.Contains(h.logs.String(), "value-that-stays-secret") {
		t.Error("an answer or the log has the secret value")
	}
}

func TestMCPServerErrors(t *testing.T) {
	h, _ := newMCPHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	remote := map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp"}
	for _, c := range []struct {
		name         string
		status       int
		code         string
		method, path string
		body         any
		want         string
	}{
		{"bad url", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github", map[string]any{"transport": "http", "url": "ftp://x"}, "url"},
		{"no url", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github", map[string]any{"transport": "http"}, "url"},
		{"bad transport", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github", map[string]any{"transport": "pipe"}, "transport"},
		{"bad name", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/Bad_Name", remote, "name"},
		{"bad scope", 400, "invalid_argument", "PUT", "/v1/mcp/servers/sandbox:-x/github", remote, "scope"},
		{"timeout overflow", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github",
			map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp", "timeout_seconds": int64(1) << 40}, "timeout_seconds"},
		{"negative timeout", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github",
			map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp", "timeout_seconds": -1}, "timeout_seconds"},
		{"unknown field", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github",
			map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp", "colour": "red"}, "colour"},
		{"unknown agent", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github",
			map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp", "agents": []string{"nobody"}}, "agents"},
		{"credential header", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github",
			map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp", "headers": map[string]string{"Authorization": "Bearer abc"}}, "Authorization"},
		{"oauth with http", 400, "invalid_argument", "PUT", "/v1/mcp/servers/global/github",
			map[string]any{"transport": "http", "url": "http://192.0.2.1/mcp", "auth": map[string]any{"oauth": true}}, "https URL"},
		{"bad list scope", 400, "invalid_argument", "GET", "/v1/mcp/servers?scope=-x", nil, "scope"},
		{"global as sandbox", 400, "invalid_argument", "GET", "/v1/mcp/servers?sandbox=global", nil, "sandbox"},
		{"get missing", 404, "not_found", "GET", "/v1/mcp/servers/global/nothing", nil, "global/nothing"},
		{"approve missing", 404, "not_found", "POST", "/v1/mcp/servers/global/nothing/approve", nil, "global/nothing"},
		{"delete missing", 404, "not_found", "DELETE", "/v1/mcp/servers/box/nothing", nil, "box/nothing"},
		{"delete bad name", 400, "invalid_argument", "DELETE", "/v1/mcp/servers/global/Bad", nil, "name"},
		{"no sandbox", 404, "not_found", "GET", "/v1/sandboxes/nobox/mcp", nil, "nobox"},
	} {
		e := h.expectError(c.status, c.code, c.method, c.path, c.body)
		if !strings.Contains(e.Message, c.want) {
			t.Errorf("%s: message %q, want %q in it", c.name, e.Message, c.want)
		}
	}
	// No answer holds the value of a header.
	if strings.Contains(string(h.allBodies()), "Bearer abc") {
		t.Error("an answer has the value of a header")
	}
}

// TestMCPSourceEnv checks the source env of a put request, which sandpit
// env up gives: the definition waits for an approval, and keeps it only
// while a put does not change it.
func TestMCPSourceEnv(t *testing.T) {
	h, _ := newMCPHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude", State: sandbox.StateRunning})
	env := map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp", "source": "env"}
	var got api.McpServer
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/box/docs", env, &got)
	if deref(got.Source) != api.McpServerSourceEnv || deref(got.Approved) || deref(got.Scope) != "box" {
		t.Fatalf("put %+v", got)
	}
	h.expect(http.StatusOK, "POST", "/v1/mcp/servers/box/docs/approve", nil, &got)
	// The same spec keeps the approval.
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/sandbox:box/docs", env, &got)
	if deref(got.Source) != api.McpServerSourceEnv || !deref(got.Approved) {
		t.Fatalf("put of the same spec %+v", got)
	}
	// A change needs a new approval.
	changed := maps.Clone(env)
	changed["tools_deny"] = []string{"delete_*"}
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/box/docs", changed, &got)
	if deref(got.Approved) {
		t.Fatalf("a change kept the approval: %+v", got)
	}
	// With no source, or the source user, the definition has the source
	// user and is approved.
	user := maps.Clone(changed)
	delete(user, "source")
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/box/docs", user, &got)
	if deref(got.Source) != api.McpServerSourceUser || !deref(got.Approved) {
		t.Fatalf("put with no source %+v", got)
	}
	user["source"] = "user"
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/box/other", user, &got)
	if deref(got.Source) != api.McpServerSourceUser || !deref(got.Approved) {
		t.Fatalf("put with the source user %+v", got)
	}

	for _, c := range []struct {
		name, path, source, want string
	}{
		{"global", "/v1/mcp/servers/global/docs", "env", "sandbox scope"},
		{"empty scope form", "/v1/mcp/servers/sandbox:global/docs", "env", ""},
		{"unknown source", "/v1/mcp/servers/box/docs", "kit-\u001b" + strings.Repeat("x", 64), "source must be user or env"},
	} {
		body := maps.Clone(env)
		body["source"] = c.source
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", c.path, body)
		if !strings.Contains(e.Message, c.want) || strings.ContainsRune(e.Message, 0x1b) || len(e.Message) > 200 {
			t.Errorf("%s: message %q, want %q in it", c.name, e.Message, c.want)
		}
	}
}

func TestMCPFileErrors(t *testing.T) {
	h, path := newMCPHarness(t)
	remote := map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp"}
	h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/global/github", remote, nil)

	// A hand edit that is not valid: each change answers 409 and names
	// the file.
	if err := os.WriteFile(path, []byte("version: 1\nservers:\n  - name: Bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/v1/mcp/servers/global/other", remote},
		{"POST", "/v1/mcp/servers/global/github/approve", nil},
		{"DELETE", "/v1/mcp/servers/global/github", nil},
	} {
		e := h.expectError(http.StatusConflict, "conflict", rt.method, rt.path, rt.body)
		if !strings.Contains(e.Message, path) || deref(e.Hint) != "Correct or remove the MCP server file, then try again." {
			t.Errorf("%s %s: error %+v", rt.method, rt.path, e)
		}
	}
	// Reads use the copy in memory.
	h.expect(http.StatusOK, "GET", "/v1/mcp/servers/global/github", nil, nil)

	// A file that cannot be read is an internal error.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	e := h.expectError(http.StatusInternalServerError, "internal", "PUT", "/v1/mcp/servers/global/other", remote)
	if !strings.Contains(e.Message, path) || !strings.Contains(deref(e.Hint), "sandpit daemon logs") {
		t.Errorf("error %+v", e)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	// A full scope is a conflict, not an error of the file.
	for i := range mcpdef.MaxServersPerScope {
		h.expect(http.StatusOK, "PUT", fmt.Sprintf("/v1/mcp/servers/box/s%d", i), remote, nil)
	}
	e = h.expectError(http.StatusConflict, "conflict", "PUT", "/v1/mcp/servers/box/one-more", remote)
	if e.Hint != nil || !strings.Contains(e.Message, "64") {
		t.Errorf("error over the limit %+v", e)
	}
}

func TestMCPErrorMapping(t *testing.T) {
	f := &fakeMCP{}
	h := newHarness(t, func(o *Options) { o.MCP = f })
	remote := map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp"}
	for _, c := range []struct {
		err    error
		status int
		code   string
		hint   string
	}{
		{&mcpgw.FileError{Path: "/cfg/mcp.yaml", Err: fmt.Errorf("%w: servers[0].name: bad", mcpdef.ErrInvalid)}, 409, "conflict", "Correct or remove"},
		{&mcpgw.FileError{Path: "/cfg/mcp.yaml", Err: errors.New("no space left on device")}, 500, "internal", "sandpit daemon logs"},
		{fmt.Errorf("%w: global/x", mcpdef.ErrNotFound), 404, "not_found", ""},
		{&mcpdef.FieldError{Field: "url", Msg: "give the URL"}, 400, "invalid_argument", ""},
		{fmt.Errorf("%w: the scope is full", mcpdef.ErrLimit), 409, "conflict", ""},
		{errors.New("something broke"), 500, "internal", ""},
	} {
		f.setErr(c.err)
		for _, rt := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/v1/mcp/servers", nil},
			{"GET", "/v1/mcp/servers/global/x", nil},
			{"PUT", "/v1/mcp/servers/global/x", remote},
			{"POST", "/v1/mcp/servers/global/x/approve", nil},
			{"DELETE", "/v1/mcp/servers/global/x", nil},
		} {
			e := h.expectError(c.status, c.code, rt.method, rt.path, rt.body)
			if !strings.Contains(deref(e.Hint), c.hint) || (c.hint == "" && e.Hint != nil) {
				t.Errorf("%v: %s %s: hint %q", c.err, rt.method, rt.path, deref(e.Hint))
			}
		}
	}
}

func TestSandboxMCP(t *testing.T) {
	f := &fakeMCP{}
	h := newHarness(t, func(o *Options) { o.MCP = f })
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude", State: sandbox.StateRunning})
	mgr.add(&sandbox.Sandbox{ID: "0123456789ac", Name: "idle", Agent: "codex", State: sandbox.StateStopped})
	mgr.add(&sandbox.Sandbox{ID: "0123456789ad", Name: "plain", Agent: "claude", State: sandbox.StateRunning, NoMCP: true})
	mgr.add(&sandbox.Sandbox{ID: "0123456789ae", Name: "box-mcp-files", State: sandbox.StateRunning,
		Helper: &sandbox.HelperInfo{Kind: sandbox.HelperKindMCP, Parent: "box", ParentID: "0123456789ab", Server: "box/files"}})
	last := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("x", 3600))
	f.setStatus(mcpgw.SandboxStatus{
		Servers: []mcpgw.ServerStatus{
			{Name: "files", Scope: "box", Transport: mcpdef.TransportStdio, State: mcpgw.StateFailed,
				Error: "the program stopped", Warnings: []string{"not shown"}},
			{Name: "github", Scope: "global", Transport: mcpdef.TransportHTTP, State: mcpgw.StateReady, Tools: 2, LastCallAt: last},
			{Name: "notes", Scope: "box", Transport: mcpdef.TransportSSE, State: mcpgw.StateNeedsApproval,
				Warnings: []string{"This sandbox definition waits for approval.", "Approve it."}},
		},
		Tools: []mcpgw.ToolInfo{
			{Server: "global/github", Name: "gh_search", UpstreamName: "search", Description: "Search code.", Allowed: true},
			{Server: "global/github", Name: "gh_delete", UpstreamName: "delete"},
		},
	})

	// A sandbox that runs gives its tools when asked.
	var st api.SandboxMcp
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/0123456789ab/mcp?tools=true", nil, &st)
	if calls := f.lastCalls(); len(calls) != 1 || calls[0] != (statusCall{mcpgw.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude"}, true}) {
		t.Errorf("status calls %+v", calls)
	}
	if !st.Enabled || st.GatewayUrl != "http://mcp.sandpit.internal:8811/mcp" || len(st.Servers) != 3 || st.Tools == nil || len(*st.Tools) != 2 {
		t.Fatalf("sandbox mcp %+v", st)
	}
	files, github, notes := st.Servers[0], st.Servers[1], st.Servers[2]
	if files.State != api.McpServerStatusStateFailed || deref(files.Error) != "the program stopped" ||
		deref(files.Helper) != "helper-box-box/files" || files.LastCallAt != nil || files.Tools != 0 {
		t.Errorf("files %+v", files)
	}
	if github.State != api.McpServerStatusStateReady || github.Tools != 2 || github.Error != nil || github.Helper != nil ||
		github.LastCallAt == nil || !github.LastCallAt.Equal(last) || github.LastCallAt.Location() != time.UTC {
		t.Errorf("github %+v", github)
	}
	if notes.Transport != api.McpTransportSSE || deref(notes.Error) != "This sandbox definition waits for approval. Approve it." {
		t.Errorf("notes %+v", notes)
	}
	tools := *st.Tools
	if t0 := tools[0]; t0.Server != "global/github" || t0.Name != "gh_search" || deref(t0.UpstreamName) != "search" ||
		deref(t0.Description) != "Search code." || !t0.Allowed ||
		tools[1].Allowed || tools[1].Description != nil || deref(tools[1].UpstreamName) != "delete" {
		t.Errorf("tools %+v", tools)
	}

	for _, c := range []struct {
		name, path string
		// call is the tools value of the Status call; no call when nil.
		call    *bool
		enabled bool
		servers int
		tools   int // -1: no tools field
	}{
		{"no tools parameter", "/v1/sandboxes/box/mcp", ptr(false), true, 3, -1},
		{"tools=false", "/v1/sandboxes/box/mcp?tools=false", ptr(false), true, 3, -1},
		{"stopped sandbox", "/v1/sandboxes/idle/mcp?tools=true", ptr(false), true, 3, 0},
		{"no MCP gateway", "/v1/sandboxes/plain/mcp?tools=true", ptr(false), false, 3, 0},
		{"helper sandbox", "/v1/sandboxes/box-mcp-files/mcp?tools=true", nil, false, 0, 0},
	} {
		f.resetCalls()
		var st api.SandboxMcp
		h.expect(http.StatusOK, "GET", c.path, nil, &st)
		calls := f.lastCalls()
		if c.call == nil && len(calls) != 0 || c.call != nil && (len(calls) != 1 || calls[0].tools != *c.call) {
			t.Errorf("%s: status calls %+v", c.name, calls)
		}
		n := -1
		if st.Tools != nil {
			n = len(*st.Tools)
		}
		if st.Enabled != c.enabled || len(st.Servers) != c.servers || n != c.tools || st.Servers == nil || st.GatewayUrl != netconf.MCPURL {
			t.Errorf("%s: %+v", c.name, st)
		}
	}

	// With the setting off, no sandbox has the MCP gateway.
	if err := h.live.SetMCPGateway(false); err != nil {
		t.Fatal(err)
	}
	f.resetCalls()
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/mcp?tools=true", nil, &st)
	if st.Enabled || st.Tools == nil || len(*st.Tools) != 0 {
		t.Errorf("setting off: %+v", st)
	}
	if calls := f.lastCalls(); len(calls) != 1 || calls[0].tools {
		t.Errorf("setting off: status calls %+v", calls)
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/nobox/mcp", nil)

	// With no sandbox manager, the answer is the error of the manager.
	h2 := newHarness(t, func(o *Options) { o.MCP = f })
	h2.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/sandboxes/box/mcp", nil)
}

func TestMCPHooks(t *testing.T) {
	rec := recordHooks(t)
	h, _ := newMCPHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	helper := &sandbox.HelperInfo{Kind: sandbox.HelperKindMCP, Parent: "box", ParentID: "0123456789ab", Server: "global/files"}
	mgr.add(&sandbox.Sandbox{ID: "0123456789ac", Name: "box-mcp-files", State: sandbox.StateRunning, Helper: helper})

	for _, c := range []struct {
		mcp   any
		noMCP bool
	}{{false, true}, {true, false}, {nil, false}} {
		body := map[string]any{"agent": "claude", "workspace": "/home/u/proj"}
		if c.mcp != nil {
			body["mcp"] = c.mcp
		}
		rec.expect(t, "createMCPOptions", func() {
			h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", body, nil)
		})
		mgr.mu.Lock()
		got := mgr.lastReq.NoMCP
		mgr.mu.Unlock()
		if got != c.noMCP {
			t.Errorf("mcp %v: NoMCP %v, want %v", c.mcp, got, c.noMCP)
		}
	}
	for _, c := range []struct {
		credentials any
		none        bool
	}{{false, true}, {true, false}, {nil, false}} {
		body := map[string]any{"agent": "shell", "workspace": "/home/u/proj"}
		if c.credentials != nil {
			body["credentials"] = c.credentials
		}
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", body, nil)
		mgr.mu.Lock()
		got := mgr.lastReq.NoCredentials
		mgr.mu.Unlock()
		if got != c.none {
			t.Errorf("credentials %v: NoCredentials %v, want %v", c.credentials, got, c.none)
		}
	}
	rec.expect(t, "filterHelpers", func() {
		var list []api.Sandbox
		h.expect(http.StatusOK, "GET", "/v1/sandboxes", nil, &list)
		for _, sb := range list {
			if sb.Helper != nil {
				t.Errorf("a helper sandbox in the list: %+v", sb)
			}
		}
		h.expect(http.StatusOK, "GET", "/v1/sandboxes?helpers=true", nil, &list)
		n := 0
		for _, sb := range list {
			if sb.Helper != nil {
				n++
			}
		}
		if n != 1 {
			t.Errorf("list with helpers: %d helpers, want 1", n)
		}
	})
	rec.expect(t, "fillSandboxHelper", func() {
		out := apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
		if out.Helper != nil {
			t.Errorf("helper %+v", out.Helper)
		}
		out = apiSandbox(&sandbox.Sandbox{ID: "0123456789ac", Name: "box-mcp-files", Helper: helper})
		if out.Helper == nil || *out.Helper != (api.SandboxHelper{Kind: api.SandboxHelperKindMcp, Parent: "box", Server: "global/files"}) {
			t.Errorf("helper %+v", out.Helper)
		}
	})
	rec.expect(t, "fillRecordMCP", func() {
		out := apiRecord(audit.Record{Sandbox: "box", Host: "example.com", Port: 443, Decision: "allow"})
		if out.McpServer != nil || out.McpTool != nil || out.McpMethod != nil || out.Host != "example.com" {
			t.Errorf("record %+v", out)
		}
		out = apiRecord(audit.Record{Sandbox: "box", Host: "mcp.example.com", Port: 443, Decision: "allow",
			MCPServer: "global/github", MCPTool: "search", MCPMethod: "tools/call"})
		if deref(out.McpServer) != "global/github" || deref(out.McpTool) != "search" || deref(out.McpMethod) != "tools/call" {
			t.Errorf("record %+v", out)
		}
	})
	rec.expect(t, "fillSystemInfoMCP", func() {
		var info api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
		if info.Mcp == nil || !info.Mcp.Gateway || info.Mcp.Servers != 0 {
			t.Errorf("system info mcp %+v", info.Mcp)
		}
	})
	rec.expect(t, "fillSettingsMCP", func() {
		var got api.DaemonSettings
		h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
		if got.McpGateway == nil || !*got.McpGateway {
			t.Errorf("settings mcp_gateway %v", got.McpGateway)
		}
	})
	rec.expect(t, "updateSettingsMCP", func() {
		h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"backend": "gvisor"}, nil)
	})
	if strings.Contains(h.logs.String(), "mcp_gateway") {
		t.Error("a change with no mcp_gateway logs mcp_gateway")
	}
	// A change of mcp_gateway goes to the settings file and to the log
	// line of the change, with the other fields of the request.
	var got api.DaemonSettings
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"backend": "libkrun", "mcp_gateway": false}, &got)
	if got.McpGateway == nil || *got.McpGateway || h.live.Get().MCPGatewayEnabled() || h.live.Get().Backend != "libkrun" {
		t.Errorf("settings %+v, gateway %v", got, h.live.Get().MCPGatewayEnabled())
	}
	if logs := h.logs.String(); !strings.Contains(logs, `"mcp_gateway":false`) || !strings.Contains(logs, `"backend":"libkrun"`) {
		t.Errorf("no log line of the change: %s", logs)
	}
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.Mcp == nil || info.Mcp.Gateway {
		t.Errorf("system info mcp %+v", info.Mcp)
	}
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"mcp_gateway": true}, &got)
	if !h.live.Get().MCPGatewayEnabled() {
		t.Error("the setting did not change back")
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/system/settings", map[string]any{"mcp_gateway": "yes"})
}

func TestMCPScopes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.yaml")
	th := newTokenHarness(t, mcpOption(t, path))
	th.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateStopped})
	values := map[tokens.Scope]string{}
	for _, sc := range []tokens.Scope{tokens.ScopeRead, tokens.ScopeRun, tokens.ScopeAdmin} {
		_, values[sc] = th.token("t-"+string(sc), sc)
	}
	remote := map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp"}
	for _, c := range []struct {
		method, path string
		body         any
		need         tokens.Scope
		status       int
	}{
		{"PUT", "/v1/mcp/servers/global/github", remote, tokens.ScopeAdmin, http.StatusOK},
		{"GET", "/v1/mcp/servers", nil, tokens.ScopeRead, http.StatusOK},
		{"GET", "/v1/mcp/servers/global/github", nil, tokens.ScopeRead, http.StatusOK},
		{"GET", "/v1/sandboxes/box/mcp?tools=true", nil, tokens.ScopeRead, http.StatusOK},
		{"POST", "/v1/mcp/servers/global/github/approve", nil, tokens.ScopeAdmin, http.StatusOK},
		{"DELETE", "/v1/mcp/servers/global/github", nil, tokens.ScopeAdmin, http.StatusNoContent},
	} {
		for _, sc := range []tokens.Scope{tokens.ScopeRead, tokens.ScopeRun, tokens.ScopeAdmin} {
			th.srv.limiter.resetForTest()
			a := th.send(TransportSSH, c.method, c.path, values[sc], c.body)
			if !sc.Allows(c.need) {
				if e := a.apiError(t); a.status != http.StatusForbidden || deref(e.Reason) != reasonInsufficientScope {
					t.Errorf("%s %s with %s: status %d %+v, want 403", c.method, c.path, sc, a.status, e)
				}
				continue
			}
			if a.status != c.status {
				t.Errorf("%s %s with %s: status %d %s, want %d", c.method, c.path, sc, a.status, a.body, c.status)
			}
		}
	}
}

func TestMCPSDK(t *testing.T) {
	h, _ := newMCPHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude", State: sandbox.StateStopped})
	fake := clienttest.New(t)
	fake.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped})
	fc, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, c := range []*client.Client{serveLocal(t, h), fc} {
		spec := api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example.com/mcp"),
			Auth: &api.McpAuth{Secret: ptr("gh-token")}, Forward: &[]api.McpForward{api.McpForwardSampling}}
		got, err := c.PutMCPServer(ctx, "global", "github", spec)
		if err != nil || !deref(got.Approved) || deref(got.Source) != api.McpServerSourceUser ||
			deref(got.AuthState) != api.McpServerAuthStateMissing || got.Auth == nil || deref(got.Auth.Kind) != api.McpAuthKindBearer {
			t.Fatalf("client %d: put %+v, %v", i, got, err)
		}
		local := api.McpServerSpec{Transport: api.McpTransportStdio, Command: &[]string{"npx", "-y", "files"},
			Image: ptr("ghcr.io/example/node:1"), Agents: &[]string{"claude"}}
		if got, err = c.PutMCPServer(ctx, "sandbox:box", "files", local); err != nil || deref(got.Scope) != "box" {
			t.Fatalf("client %d: put of a sandbox definition %+v, %v", i, got, err)
		}
		other := api.McpServerSpec{Transport: api.McpTransportSSE, Url: ptr("https://other.example.com/sse"), Agents: &[]string{"codex"}}
		if _, err = c.PutMCPServer(ctx, "global", "other", other); err != nil {
			t.Fatalf("client %d: put %v", i, err)
		}
		if got, err = c.MCPServer(ctx, "global", "github"); err != nil || deref(got.Url) != "https://mcp.example.com/mcp" {
			t.Errorf("client %d: get %+v, %v", i, got, err)
		}

		keys := func(list []api.McpServer) []string {
			var out []string
			for _, srv := range list {
				out = append(out, deref(srv.Scope)+"/"+deref(srv.Name))
			}
			return out
		}
		list, err := c.ListMCPServers(ctx, nil)
		if want := []string{"global/github", "global/other", "box/files"}; err != nil || !slices.Equal(keys(list), want) {
			t.Errorf("client %d: list %v, %v, want %v", i, keys(list), err, want)
		}
		list, err = c.ListMCPServers(ctx, &api.ListMcpServersParams{Sandbox: ptr("box")})
		if want := []string{"box/files", "global/github", "global/other"}; err != nil || !slices.Equal(keys(list), want) {
			t.Errorf("client %d: list for the sandbox %v, %v, want %v", i, keys(list), err, want)
		}
		list, err = c.ListMCPServers(ctx, &api.ListMcpServersParams{Scope: ptr("global")})
		if want := []string{"global/github", "global/other"}; err != nil || !slices.Equal(keys(list), want) {
			t.Errorf("client %d: list of a scope %v, %v, want %v", i, keys(list), err, want)
		}

		// A change of forward needs a new approval.
		spec.Forward = &[]api.McpForward{api.McpForwardElicitation, api.McpForwardSampling}
		if got, err = c.PutMCPServer(ctx, "global", "github", spec); err != nil || deref(got.Approved) {
			t.Errorf("client %d: change of forward %+v, %v", i, got, err)
		}
		st, err := c.SandboxMCP(ctx, "box", true)
		if err != nil || !st.Enabled || st.GatewayUrl != netconf.MCPURL || st.Tools == nil || len(*st.Tools) != 0 {
			t.Fatalf("client %d: sandbox mcp %+v, %v", i, st, err)
		}
		// The definition for codex is not in the list of a claude sandbox.
		states := map[string]string{}
		for _, s := range st.Servers {
			states[s.Scope+"/"+s.Name] = string(s.State) + " " + deref(s.Helper)
		}
		if want := map[string]string{"box/files": "stopped box-mcp-files", "global/github": "needs_approval "}; !maps.Equal(states, want) {
			t.Errorf("client %d: states %v, want %v", i, states, want)
		}
		if got, err = c.ApproveMCPServer(ctx, "global", "github"); err != nil || !deref(got.Approved) {
			t.Errorf("client %d: approve %+v, %v", i, got, err)
		}

		check := func(call string, err error, status int, code string) {
			t.Helper()
			var ce *client.Error
			if !errors.As(err, &ce) || ce.Status != status || ce.Code != code || ce.Message == "" {
				t.Errorf("client %d, %s: error %#v, want %d %s", i, call, err, status, code)
			}
		}
		_, err = c.MCPServer(ctx, "global", "nothing")
		check("get missing", err, http.StatusNotFound, client.CodeNotFound)
		_, err = c.ApproveMCPServer(ctx, "global", "nothing")
		check("approve missing", err, http.StatusNotFound, client.CodeNotFound)
		_, err = c.PutMCPServer(ctx, "global", "Bad", spec)
		check("bad name", err, http.StatusBadRequest, client.CodeInvalid)
		_, err = c.PutMCPServer(ctx, "global", "bad-url", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("ftp://x")})
		check("bad url", err, http.StatusBadRequest, client.CodeInvalid)
		_, err = c.PutMCPServer(ctx, "global", "slow", api.McpServerSpec{Transport: api.McpTransportHTTP,
			Url: ptr("https://mcp.example.com/mcp"), TimeoutSeconds: ptr(math.MaxInt32)})
		check("timeout", err, http.StatusBadRequest, client.CodeInvalid)
		_, err = c.SandboxMCP(ctx, "nobox", false)
		check("no sandbox", err, http.StatusNotFound, client.CodeNotFound)

		if err = c.DeleteMCPServer(ctx, "global", "github"); err != nil {
			t.Errorf("client %d: delete %v", i, err)
		}
		check("delete again", c.DeleteMCPServer(ctx, "global", "github"), http.StatusNotFound, client.CodeNotFound)
	}
}
