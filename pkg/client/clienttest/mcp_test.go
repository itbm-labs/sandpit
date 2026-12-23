package clienttest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// expectMCPError checks that err is a *client.Error with status and code,
// and with want in its message.
func expectMCPError(t *testing.T, what string, err error, status int, code, want string) {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) || e.Status != status || e.Code != code || !strings.Contains(e.Message, want) {
		t.Errorf("%s: error %#v, want %d %s with %q", what, err, status, code, want)
	}
}

func mcpKeys(list []api.McpServer) []string {
	var out []string
	for _, srv := range list {
		out = append(out, deref(srv.Scope)+"/"+deref(srv.Name))
	}
	return out
}

func TestMCPServers(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	remote := api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example.com/mcp"),
		Auth: &api.McpAuth{Secret: ptr("gh-token")}, Forward: &[]api.McpForward{api.McpForwardSampling}}

	// A new definition is approved, with the source user and the
	// default auth kind.
	got, err := c.PutMCPServer(ctx, "global", "github", remote)
	if err != nil {
		t.Fatal(err)
	}
	if deref(got.Name) != "github" || deref(got.Scope) != "global" || deref(got.Source) != api.McpServerSourceUser ||
		!deref(got.Approved) || !deref(got.Enabled) || got.CreatedAt == nil || deref(got.Auth.Kind) != api.McpAuthKindBearer ||
		deref(got.AuthState) != api.McpServerAuthStateMissing {
		t.Errorf("put %+v", got)
	}
	created := *got.CreatedAt

	// The auth state follows the secrets of the scope and the global
	// scope.
	srv.Lock()
	srv.Secrets["global/gh-token"] = api.Secret{Name: "gh-token", Scope: "global", Kind: "custom"}
	srv.Unlock()
	if got, err = c.MCPServer(ctx, "global", "github"); err != nil || deref(got.AuthState) != api.McpServerAuthStateSecret {
		t.Errorf("get %+v, %v", got, err)
	}

	// A change keeps the approval and the time, but a change of forward
	// needs a new approval.
	remote.Headers = &map[string]string{"X-Team": "core"}
	if got, err = c.PutMCPServer(ctx, "global", "github", remote); err != nil || !deref(got.Approved) || !got.CreatedAt.Equal(created) {
		t.Errorf("change %+v, %v", got, err)
	}
	remote.Forward = &[]api.McpForward{api.McpForwardSampling, api.McpForwardElicitation}
	if got, err = c.PutMCPServer(ctx, "global", "github", remote); err != nil || deref(got.Approved) {
		t.Errorf("change of forward %+v, %v", got, err)
	}
	// A definition that waits for approval keeps waiting after a change.
	remote.Headers = nil
	if got, err = c.PutMCPServer(ctx, "global", "github", remote); err != nil || deref(got.Approved) {
		t.Errorf("change while it waits %+v, %v", got, err)
	}
	if got, err = c.ApproveMCPServer(ctx, "global", "github"); err != nil || !deref(got.Approved) {
		t.Errorf("approve %+v, %v", got, err)
	}

	// A definition from an environment file, added with no check.
	srv.AddMCPServer(api.McpServer{Name: ptr("env-files"), Scope: ptr("sandbox:box"), Source: ptr(api.McpServerSourceEnv),
		Approved: ptr(false), Transport: api.McpTransportStdio, Command: &[]string{"files"}})
	local := api.McpServerSpec{Transport: api.McpTransportStdio, Command: &[]string{"npx", "-y", "notes"}, Enabled: ptr(false)}
	if got, err = c.PutMCPServer(ctx, "box", "notes", local); err != nil || deref(got.Scope) != "box" || deref(got.Enabled) ||
		deref(got.AuthState) != api.McpServerAuthStateNone {
		t.Errorf("put of a sandbox definition %+v, %v", got, err)
	}
	// An env definition that the user changes becomes a user definition,
	// and it is approved.
	if got, err = c.PutMCPServer(ctx, "box", "env-files", api.McpServerSpec{Transport: api.McpTransportStdio,
		Command: &[]string{"files", "--verbose"}}); err != nil || !deref(got.Approved) || deref(got.Source) != api.McpServerSourceUser {
		t.Errorf("change of an env definition %+v, %v", got, err)
	}
	srv.AddMCPServer(api.McpServer{Name: ptr("github"), Scope: ptr("box"), Transport: api.McpTransportHTTP,
		Url: ptr("https://other.example.com/mcp"), Auth: &api.McpAuth{Oauth: ptr(true)}})

	all := []string{"global/github", "box/env-files", "box/github", "box/notes"}
	if keys := mcpKeys(srv.MCPServers()); !slices.Equal(keys, all) {
		t.Errorf("MCPServers %v", keys)
	}
	for _, c2 := range []struct {
		params *api.ListMcpServersParams
		want   []string
	}{
		{nil, all},
		{&api.ListMcpServersParams{Scope: ptr("global")}, []string{"global/github"}},
		{&api.ListMcpServersParams{Scope: ptr("sandbox:box")}, []string{"box/env-files", "box/github", "box/notes"}},
		// The definitions of a sandbox: its own definition hides the
		// global one with the same name.
		{&api.ListMcpServersParams{Sandbox: ptr("box")}, []string{"box/env-files", "box/github", "box/notes"}},
		{&api.ListMcpServersParams{Sandbox: ptr("other")}, []string{"global/github"}},
		{&api.ListMcpServersParams{Sandbox: ptr("box"), Scope: ptr("global")}, nil},
	} {
		list, err := c.ListMCPServers(ctx, c2.params)
		if err != nil || !slices.Equal(mcpKeys(list), c2.want) {
			t.Errorf("list %+v: %v, %v, want %v", c2.params, mcpKeys(list), err, c2.want)
		}
		for _, s := range list {
			if s.AuthState == nil {
				t.Errorf("list %+v: %s has no auth state", c2.params, deref(s.Name))
			}
		}
	}
	if list, err := c.ListMCPServers(ctx, &api.ListMcpServersParams{Scope: ptr("box")}); err != nil || len(list) != 3 ||
		deref(list[1].AuthState) != api.McpServerAuthStateLoginNeeded {
		t.Errorf("oauth auth state %+v, %v", list, err)
	}

	// DELETE also removes the helper sandboxes of the server.
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	srv.AddSandbox(api.Sandbox{Name: "box-mcp-notes", Helper: &api.SandboxHelper{Kind: api.SandboxHelperKindMcp, Parent: "box", Server: "box/notes"}})
	if err := c.DeleteMCPServer(ctx, "sandbox:box", "notes"); err != nil {
		t.Fatal(err)
	}
	list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Helpers: ptr(true)})
	if err != nil || len(list) != 1 || list[0].Name != "box" {
		t.Errorf("sandboxes after the delete %+v, %v", list, err)
	}
	_, err = c.MCPServer(ctx, "box", "notes")
	expectMCPError(t, "get after delete", err, http.StatusNotFound, client.CodeNotFound, "box/notes")
}

func TestMCPServerSourceEnv(t *testing.T) {
	c, _ := newStubClient(t)
	ctx := context.Background()
	env := api.McpServerSourceEnv
	spec := api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example.com/mcp"), Source: &env}

	// A new definition with the source env waits for an approval.
	got, err := c.PutMCPServer(ctx, "sandbox:box", "linear", spec)
	if err != nil || deref(got.Source) != api.McpServerSourceEnv || deref(got.Approved) || got.CreatedAt == nil {
		t.Fatalf("put %+v, %v", got, err)
	}
	created := *got.CreatedAt
	if got, err = c.ApproveMCPServer(ctx, "box", "linear"); err != nil || !deref(got.Approved) {
		t.Fatalf("approve %+v, %v", got, err)
	}
	// The same spec keeps the approval and the time.
	if got, err = c.PutMCPServer(ctx, "box", "linear", spec); err != nil || !deref(got.Approved) || !got.CreatedAt.Equal(created) {
		t.Errorf("same spec %+v, %v", got, err)
	}
	// A change needs a new approval, and a second put of the changed
	// spec keeps it waiting.
	spec.Headers = &map[string]string{"X-Team": "web"}
	for i := range 2 {
		if got, err = c.PutMCPServer(ctx, "box", "linear", spec); err != nil || deref(got.Approved) ||
			deref(got.Source) != api.McpServerSourceEnv {
			t.Errorf("change %d: %+v, %v", i, got, err)
		}
	}
	// A put with no source, or with the source user, gives the source
	// user.
	user := api.McpServerSourceUser
	for _, source := range []*api.McpServerSource{nil, &user} {
		spec.Source = source
		if got, err = c.PutMCPServer(ctx, "box", "linear", spec); err != nil || deref(got.Source) != api.McpServerSourceUser {
			t.Errorf("put with the source %v: %+v, %v", source, got, err)
		}
	}

	spec.Source = &env
	_, err = c.PutMCPServer(ctx, "global", "linear", spec)
	expectMCPError(t, "env in global", err, http.StatusBadRequest, client.CodeInvalid, "sandbox scope")
	bad := api.McpServerSource("admin")
	spec.Source = &bad
	_, err = c.PutMCPServer(ctx, "box", "linear", spec)
	expectMCPError(t, "unknown source", err, http.StatusBadRequest, client.CodeInvalid, "source must be user or env")
}

func TestMCPServerErrors(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	remote := api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example.com/mcp")}
	for _, c2 := range []struct {
		what  string
		scope string
		name  string
		spec  api.McpServerSpec
		want  string
	}{
		{"bad name", "global", "Bad_Name", remote, "name"},
		{"bad scope", "sandbox:-x", "github", remote, "scope"},
		{"no url", "global", "github", api.McpServerSpec{Transport: api.McpTransportHTTP}, "url"},
		{"bad url", "global", "github", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("ftp://x")}, "url"},
		{"stdio with url", "global", "github", api.McpServerSpec{Transport: api.McpTransportStdio, Url: ptr("https://x.example.com")}, ""},
		{"credential header", "global", "github", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: remote.Url,
			Headers: &map[string]string{"Authorization": "Bearer abc"}}, "Authorization"},
		{"timeout", "global", "github", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: remote.Url, TimeoutSeconds: ptr(7200)}, "timeout_seconds"},
		{"negative timeout", "global", "github", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: remote.Url, TimeoutSeconds: ptr(-1)}, "timeout_seconds"},
		{"bad forward", "global", "github", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: remote.Url, Forward: &[]api.McpForward{"roots"}}, "forward"},
	} {
		_, err := c.PutMCPServer(ctx, c2.scope, c2.name, c2.spec)
		expectMCPError(t, c2.what, err, http.StatusBadRequest, client.CodeInvalid, c2.want)
		if err != nil && strings.Contains(err.Error(), "Bearer abc") {
			t.Errorf("%s: the error has the value of a header", c2.what)
		}
	}
	_, err := c.MCPServer(ctx, "global", "nothing")
	expectMCPError(t, "get", err, http.StatusNotFound, client.CodeNotFound, "global/nothing")
	_, err = c.ApproveMCPServer(ctx, "sandbox:box", "nothing")
	expectMCPError(t, "approve", err, http.StatusNotFound, client.CodeNotFound, "box/nothing")
	expectMCPError(t, "delete", c.DeleteMCPServer(ctx, "global", "nothing"), http.StatusNotFound, client.CodeNotFound, "global/nothing")
	expectMCPError(t, "delete bad name", c.DeleteMCPServer(ctx, "global", "Bad"), http.StatusBadRequest, client.CodeInvalid, "name")
	_, err = c.ListMCPServers(ctx, &api.ListMcpServersParams{Scope: ptr("-x")})
	expectMCPError(t, "list bad scope", err, http.StatusBadRequest, client.CodeInvalid, "scope")
	_, err = c.ListMCPServers(ctx, &api.ListMcpServersParams{Sandbox: ptr("global")})
	expectMCPError(t, "list global sandbox", err, http.StatusBadRequest, client.CodeInvalid, "sandbox")
	_, err = c.SandboxMCP(ctx, "nobox", false)
	expectMCPError(t, "sandbox mcp", err, http.StatusNotFound, client.CodeNotFound, "nobox")

	// A scope holds at most 64 definitions.
	for i := range mcpdef.MaxServersPerScope {
		if _, err := c.PutMCPServer(ctx, "box", fmt.Sprintf("s%d", i), remote); err != nil {
			t.Fatal(err)
		}
	}
	_, err = c.PutMCPServer(ctx, "box", "one-more", remote)
	expectMCPError(t, "limit", err, http.StatusConflict, "conflict", "64")
	// A change of a definition in a full scope works.
	if _, err := c.PutMCPServer(ctx, "box", "s0", remote); err != nil {
		t.Errorf("change in a full scope: %v", err)
	}
	if n := len(srv.MCPServers()); n != mcpdef.MaxServersPerScope {
		t.Errorf("%d definitions", n)
	}
}

func TestSandboxMCP(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	box := srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	srv.AddSandbox(api.Sandbox{Name: "idle", Agent: "claude", State: api.SandboxStateStopped})
	srv.AddSandbox(api.Sandbox{Name: "box-mcp-files", Helper: &api.SandboxHelper{Kind: api.SandboxHelperKindMcp, Parent: "box", Server: "box/files"}})
	srv.AddMCPServer(api.McpServer{Name: ptr("github"), Scope: ptr("global"), Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example.com/mcp")})
	srv.AddMCPServer(api.McpServer{Name: ptr("files"), Scope: ptr("box"), Transport: api.McpTransportStdio, Command: &[]string{"files"}})
	srv.AddMCPServer(api.McpServer{Name: ptr("login"), Scope: ptr("global"), Transport: api.McpTransportHTTP,
		Url: ptr("https://login.example.com/mcp"), Auth: &api.McpAuth{Oauth: ptr(true)}})
	srv.AddMCPServer(api.McpServer{Name: ptr("new"), Scope: ptr("global"), Transport: api.McpTransportSSE,
		Url: ptr("https://new.example.com/sse"), Approved: ptr(false)})
	srv.AddMCPServer(api.McpServer{Name: ptr("off"), Scope: ptr("global"), Transport: api.McpTransportHTTP,
		Url: ptr("https://off.example.com/mcp"), Enabled: ptr(false)})
	srv.AddMCPServer(api.McpServer{Name: ptr("codex-only"), Scope: ptr("global"), Transport: api.McpTransportHTTP,
		Url: ptr("https://codex.example.com/mcp"), Agents: &[]string{"codex"}})
	srv.AddMCPServer(api.McpServer{Name: ptr("elsewhere"), Scope: ptr("other"), Transport: api.McpTransportHTTP,
		Url: ptr("https://else.example.com/mcp")})
	srv.SetMCPTools("box", api.McpTool{Server: "global/github", Name: "search", Allowed: true})

	states := func(st *api.SandboxMcp) map[string]string {
		out := map[string]string{}
		for _, s := range st.Servers {
			out[s.Scope+"/"+s.Name] = string(s.State) + " " + deref(s.Helper)
		}
		return out
	}
	st, err := c.SandboxMCP(ctx, box.Id, true)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"box/files":     "ready box-mcp-files",
		"global/github": "ready ",
		"global/login":  "needs_login ",
		"global/new":    "needs_approval ",
		"global/off":    "disabled ",
	}
	if got := states(st); !st.Enabled || st.GatewayUrl != netconf.MCPURL || fmt.Sprint(got) != fmt.Sprint(want) ||
		st.Tools == nil || len(*st.Tools) != 1 || (*st.Tools)[0].Name != "search" {
		t.Errorf("sandbox mcp %+v, states %v", st, got)
	}
	names := make([]string, 0, len(st.Servers))
	for _, s := range st.Servers {
		names = append(names, s.Name)
	}
	if !slices.IsSorted(names) {
		t.Errorf("servers not sorted by name: %v", names)
	}
	// No tools field without the tools parameter.
	if st, err = c.SandboxMCP(ctx, "box", false); err != nil || st.Tools != nil {
		t.Errorf("no tools %+v, %v", st, err)
	}

	// SetMCPStatus replaces the state, and keeps the name, the scope and
	// the transport of the definition.
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	srv.SetMCPStatus("box", api.McpServerStatus{Name: "github", Scope: "x", State: api.McpServerStatusStateFailed,
		Error: ptr("the server answered 500"), LastCallAt: &at, Tools: 4})
	if st, err = c.SandboxMCP(ctx, "box", false); err != nil {
		t.Fatal(err)
	}
	for _, s := range st.Servers {
		if s.Name == "github" && (s.Scope != "global" || s.Transport != api.McpTransportHTTP || s.State != api.McpServerStatusStateFailed ||
			deref(s.Error) != "the server answered 500" || s.Tools != 4 || s.LastCallAt == nil || !s.LastCallAt.Equal(at)) {
			t.Errorf("github %+v", s)
		}
	}

	// A sandbox that does not run gives no tools, and its servers are
	// stopped.
	if st, err = c.SandboxMCP(ctx, "idle", true); err != nil || st.Tools == nil || len(*st.Tools) != 0 ||
		states(st)["global/github"] != "stopped " || states(st)["box/files"] != "" {
		t.Errorf("idle %+v, %v", st, err)
	}
	// A helper sandbox has no MCP gateway and no servers.
	if st, err = c.SandboxMCP(ctx, "box-mcp-files", true); err != nil || st.Enabled || len(st.Servers) != 0 || st.Servers == nil {
		t.Errorf("helper %+v, %v", st, err)
	}
}

func TestMCPHooks(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	srv.AddMCPServer(api.McpServer{Name: ptr("github"), Scope: ptr("global"), Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example.com/mcp")})
	srv.AddSandbox(api.Sandbox{Name: "box-mcp-files", Helper: &api.SandboxHelper{Kind: api.SandboxHelperKindMcp, Parent: "box", Server: "box/files"}})

	// A sandbox made with mcp false has no MCP gateway.
	for _, c2 := range []struct {
		name    string
		mcp     *bool
		enabled bool
	}{{"plain", ptr(false), false}, {"with", ptr(true), true}, {"default", nil, true}} {
		start := false
		op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Name: &c2.name, Start: &start, Mcp: c2.mcp})
		if err == nil {
			_, err = c.Wait(ctx, op.Id)
		}
		if err != nil {
			t.Fatalf("create %s: %v", c2.name, err)
		}
		st, err := c.SandboxMCP(ctx, c2.name, true)
		if err != nil || st.Enabled != c2.enabled || len(st.Servers) != 1 || st.Tools == nil || len(*st.Tools) != 0 {
			t.Errorf("%s: %+v, %v", c2.name, st, err)
		}
	}

	// The helper sandboxes are in the list only with helpers=true.
	list, err := c.ListSandboxes(ctx, nil)
	if err != nil || len(list) != 3 || slices.ContainsFunc(list, func(sb api.Sandbox) bool { return sb.Helper != nil }) {
		t.Errorf("list %+v, %v", list, err)
	}
	if list, err = c.ListSandboxes(ctx, &api.ListSandboxesParams{Helpers: ptr(true)}); err != nil || len(list) != 4 {
		t.Errorf("list with helpers %+v, %v", list, err)
	}

	info, err := c.SystemInfo(ctx)
	if err != nil || info.Mcp == nil || !info.Mcp.Gateway || info.Mcp.Servers != 1 {
		t.Errorf("system info %+v, %v", info, err)
	}
	set, err := c.DaemonSettings(ctx)
	if err != nil || set.McpGateway == nil || !*set.McpGateway {
		t.Errorf("settings %+v, %v", set, err)
	}
	// The setting turns the MCP gateway off for all sandboxes.
	off := false
	if set, err = c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{McpGateway: &off}); err != nil || set.McpGateway == nil || *set.McpGateway {
		t.Errorf("update %+v, %v", set, err)
	}
	if info, err = c.SystemInfo(ctx); err != nil || info.Mcp == nil || info.Mcp.Gateway {
		t.Errorf("system info %+v, %v", info, err)
	}
	if st, err := c.SandboxMCP(ctx, "with", true); err != nil || st.Enabled {
		t.Errorf("setting off: %+v, %v", st, err)
	}
}
