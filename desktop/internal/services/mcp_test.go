package services

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// mcpRequests counts the requests of the app to the MCP definitions.
func mcpRequests(e *env, method string) int {
	n := 0
	for _, r := range e.srv.RequestsTo(method, "") {
		if strings.HasPrefix(r.Path, "/v1/mcp/") || strings.HasSuffix(r.Path, "/mcp") {
			n++
		}
	}
	return n
}

func TestMcpServiceInput(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.set.Mcp
	long := strings.Repeat("a", 300)
	ok := McpRemoteRequest{Name: "linear", URL: "https://mcp.example.com/mcp"}
	bad := []struct {
		what string
		call func() error
	}{
		{"name upper case", func() error { _, err := m.Get(ctx, "global", "Linear"); return err }},
		{"name too long", func() error { _, err := m.Get(ctx, "global", strings.Repeat("a", 33)); return err }},
		{"name with slash", func() error { return m.Remove(ctx, "global", "a/b") }},
		{"name empty", func() error { return m.Logout(ctx, "global", "") }},
		{"scope reserved", func() error { _, err := m.Approve(ctx, "system", "linear"); return err }},
		{"scope control", func() error { _, err := m.SetEnabled(ctx, "dev\n", "linear", true); return err }},
		{"scope too long", func() error { _, err := m.Login(ctx, long, "linear", "manual"); return err }},
		{"login method", func() error { _, err := m.Login(ctx, "global", "linear", "device"); return err }},
		{"code empty", func() error { _, err := m.SubmitLoginCode(ctx, "op-1", ""); return err }},
		{"code too long", func() error {
			_, err := m.SubmitLoginCode(ctx, "op-1", strings.Repeat("c", maxLoginCode+1))
			return err
		}},
		{"operation ID", func() error { _, err := m.CancelLogin(ctx, ""); return err }},
		{"sandbox ID", func() error { _, err := m.Sandbox(ctx, "a\u202eb", true); return err }},
		{"list sandbox", func() error { _, err := m.List(ctx, "x\x00"); return err }},
	}
	adds := []func(r *McpRemoteRequest){
		func(r *McpRemoteRequest) { r.URL = "http://192.0.2.1/mcp" },
		func(r *McpRemoteRequest) { r.URL = "mcp.example.com" },
		func(r *McpRemoteRequest) { r.URL = "https://user:pw@mcp.example.com/" },
		func(r *McpRemoteRequest) { r.URL = "https://mcp.example.com/?api_key=x" },
		func(r *McpRemoteRequest) { r.URL = "https://" + strings.Repeat("a", 2100) },
		func(r *McpRemoteRequest) { r.Transport = "stdio" },
		func(r *McpRemoteRequest) { r.Name = "-bad" },
		func(r *McpRemoteRequest) { r.Scope = "global/x" },
		func(r *McpRemoteRequest) { r.Auth = "basic" },
		func(r *McpRemoteRequest) { r.Secret = "token" },
		func(r *McpRemoteRequest) { r.Auth = "secret" },
		func(r *McpRemoteRequest) { r.Auth, r.Secret = "secret", "bad name" },
		func(r *McpRemoteRequest) { r.Auth, r.Secret, r.Kind = "secret", "token", "header" },
		func(r *McpRemoteRequest) { r.Auth, r.Secret, r.Kind, r.Header = "secret", "token", "header", "Cookie" },
		func(r *McpRemoteRequest) { r.Auth, r.Secret, r.Kind = "secret", "token", "cookie" },
		func(r *McpRemoteRequest) { r.Auth, r.Secret, r.Scopes = "secret", "token", []string{"read"} },
		func(r *McpRemoteRequest) { r.Auth, r.Secret = "oauth", "token" },
		func(r *McpRemoteRequest) { r.Auth, r.Scopes = "oauth", []string{"a b"} },
		func(r *McpRemoteRequest) { r.Auth, r.Scopes = "oauth", []string{"read", "read"} },
		func(r *McpRemoteRequest) { r.Auth, r.Scopes = "oauth", make([]string, 33) },
		func(r *McpRemoteRequest) { r.Auth, r.ClientID = "oauth", "has space" },
	}
	for i, mod := range adds {
		req := ok
		mod(&req)
		bad = append(bad, struct {
			what string
			call func() error
		}{"add " + string(rune('a'+i)), func() error { _, err := m.AddRemote(ctx, req); return err }})
	}
	for _, c := range bad {
		if err := c.call(); errCode(err) != CodeInvalid {
			t.Errorf("%s: err = %v, want invalid_argument", c.what, err)
		}
	}
	if n := mcpRequests(e, "PUT") + mcpRequests(e, "DELETE") + mcpRequests(e, "POST"); n != 0 {
		t.Errorf("the app sent %d requests with bad input", n)
	}
}

func TestMcpServiceAddRemote(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.set.Mcp
	srv, err := m.AddRemote(ctx, McpRemoteRequest{
		Name: "linear", URL: "https://mcp.linear.app/mcp", Auth: "oauth", Scopes: []string{"read", "write"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if srv.Name != "linear" || srv.Scope != "global" || srv.Transport != "http" || !srv.OAuth || !srv.Approved || !srv.Enabled ||
		srv.Source != "user" || srv.AuthState != "login_needed" || strings.Join(srv.Scopes, " ") != "read write" {
		t.Fatalf("AddRemote = %+v", srv)
	}
	puts := e.srv.RequestsTo("PUT", "/v1/mcp/servers/global/linear")
	if len(puts) != 1 || strings.Contains(string(puts[0].Body), "source") {
		t.Fatalf("PUT requests = %d, body %s", len(puts), firstBody(puts))
	}

	// The same name again is a conflict, not a replace.
	if _, err := m.AddRemote(ctx, McpRemoteRequest{Name: "linear", URL: "https://other.example.com/mcp"}); errCode(err) != CodeConflict {
		t.Fatalf("AddRemote again: %v", err)
	}
	if got, _ := m.Get(ctx, "global", "linear"); got.URL != "https://mcp.linear.app/mcp" {
		t.Fatalf("the definition changed: %+v", got)
	}

	// A secret with the kind header, in the scope of a sandbox.
	srv, err = m.AddRemote(ctx, McpRemoteRequest{
		Name: "docs", Scope: "sandbox:dev", Transport: "sse", URL: "https://docs.example.com/sse",
		Auth: "secret", Secret: "docs-key", Kind: "header", Header: "X-Api-Key",
	})
	if err != nil {
		t.Fatal(err)
	}
	if srv.Scope != "dev" || srv.Transport != "sse" || srv.AuthSecret != "docs-key" || srv.AuthKind != "header" ||
		srv.AuthHeader != "X-Api-Key" || srv.AuthState != "missing" || srv.OAuth {
		t.Fatalf("AddRemote(secret) = %+v", srv)
	}
	// A secret with no kind is bearer.
	srv, err = m.AddRemote(ctx, McpRemoteRequest{Name: "gh", URL: "https://api.example.com/mcp", Auth: "secret", Secret: "github"})
	if err != nil || srv.AuthKind != "bearer" {
		t.Fatalf("AddRemote(bearer) = %+v, %v", srv, err)
	}

	list, err := m.List(ctx, "")
	if err != nil || len(list.Items) != 3 || list.More != 0 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if list.Items[0].Scope != "global" || list.Items[2].Scope != "dev" {
		t.Fatalf("List order = %+v", list.Items)
	}
}

func firstBody(r []clienttest.Request) string {
	if len(r) == 0 {
		return ""
	}
	return string(r[0].Body)
}

func TestMcpServiceListCleans(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddMCPServer(api.McpServer{
		Name: ptr("files"), Scope: ptr("dev"), Source: ptr(api.McpServerSourceEnv), Approved: ptr(false),
		Transport:    api.McpTransportStdio,
		Command:      ptr([]string{"npx", "-y", "@acme/files\u202e\x1b[31m"}),
		Env:          ptr(map[string]string{"LOG_LEVEL": "debug-value-1"}),
		Secrets:      ptr(map[string]string{"API_TOKEN": "files-token"}),
		NetworkAllow: ptr([]string{"api.example.com"}),
		Forward:      ptr([]api.McpForward{api.McpForwardSampling}),
	})
	e.srv.AddMCPServer(api.McpServer{
		Name: ptr("web"), Scope: ptr("global"), Transport: api.McpTransportHTTP, Url: ptr("https://web.example.com/mcp"),
		Headers: ptr(map[string]string{"X-Team": "header-value-2"}),
	})
	list, err := e.set.Mcp.List(ctx, "")
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	b, _ := json.Marshal(list)
	for _, v := range []string{"debug-value-1", "header-value-2", "\\u001b", "\\u202e"} {
		if strings.Contains(string(b), v) {
			t.Errorf("the list has %q: %s", v, b)
		}
	}
	files := list.Items[1]
	if files.Name != "files" || files.Source != "env" || files.Approved || len(files.Command) != 3 ||
		strings.Join(files.Env, ",") != "LOG_LEVEL" || strings.Join(files.Secrets, ",") != "API_TOKEN=files-token" ||
		strings.Join(files.Forward, ",") != "sampling" || files.CreatedAt == "" {
		t.Fatalf("files = %+v", files)
	}
	checkText(t, "command", files.Command[2])
	if web := list.Items[0]; strings.Join(web.Headers, ",") != "X-Team" || web.URL != "https://web.example.com/mcp" {
		t.Fatalf("web = %+v", web)
	}

	// The list of one sandbox has the global definitions and its own.
	e.srv.AddSandbox(api.Sandbox{Name: "dev", State: api.SandboxStateRunning})
	list, err = e.set.Mcp.List(ctx, "dev")
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("List(dev) = %+v, %v", list, err)
	}
	if _, err := e.set.Mcp.List(ctx, "global"); err == nil {
		t.Fatal("List(global) did not fail")
	}
}

// TestMcpServiceGetTooLarge checks that Get does not return a part of a
// definition, because the user approves what Get shows.
func TestMcpServiceGetTooLarge(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cmd := make([]string, maxMcpList+1)
	for i := range cmd {
		cmd[i] = "arg"
	}
	e.srv.AddMCPServer(api.McpServer{
		Name: ptr("files"), Scope: ptr("dev"), Source: ptr(api.McpServerSourceEnv), Approved: ptr(false),
		Transport: api.McpTransportStdio, Command: &cmd,
	})
	_, err := e.set.Mcp.Get(ctx, "sandbox:dev", "files")
	if err == nil {
		t.Fatal("Get of a definition that is too large did not fail")
	}
	if se := AsError(err); se.Code != CodeInvalid || se.Hint != "See it with: sandpit mcp inspect files --sandbox dev" {
		t.Fatalf("Get = %+v", se)
	}
	cmd = cmd[:maxMcpList]
	e.srv.AddMCPServer(api.McpServer{
		Name: ptr("files"), Scope: ptr("dev"), Source: ptr(api.McpServerSourceEnv), Approved: ptr(false),
		Transport: api.McpTransportStdio, Command: &cmd,
	})
	if got, err := e.set.Mcp.Get(ctx, "dev", "files"); err != nil || len(got.Command) != maxMcpList {
		t.Fatalf("Get = %+v, %v", got, err)
	}
}

func TestMcpServiceApproveAndEnable(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.set.Mcp
	e.srv.AddMCPServer(api.McpServer{
		Name: ptr("files"), Scope: ptr("dev"), Source: ptr(api.McpServerSourceEnv), Approved: ptr(false),
		Transport: api.McpTransportHTTP, Url: ptr("https://files.example.com/mcp"),
	})
	// A definition from an environment file that waits for approval
	// does not change.
	for _, on := range []bool{true, false} {
		if _, err := m.SetEnabled(ctx, "dev", "files", on); errCode(err) != CodeConflict {
			t.Fatalf("SetEnabled(%v) = %v, want conflict", on, err)
		}
	}
	if n := mcpRequests(e, "PUT"); n != 0 {
		t.Fatalf("the app sent %d puts", n)
	}
	srv, err := m.Approve(ctx, "sandbox:dev", "files")
	if err != nil || !srv.Approved || srv.Source != "env" {
		t.Fatalf("Approve = %+v, %v", srv, err)
	}
	ch, err := m.SetEnabled(ctx, "dev", "files", false)
	if err != nil || ch.Server.Enabled || ch.Server.Source != "user" || !strings.Contains(ch.Note, "environment file") {
		t.Fatalf("SetEnabled(off) = %+v, %v", ch, err)
	}
	ch, err = m.SetEnabled(ctx, "dev", "files", false)
	if err != nil || ch.Server.Enabled || !strings.Contains(ch.Note, "is off") {
		t.Fatalf("SetEnabled(off) again = %+v, %v", ch, err)
	}
	if _, err := m.Approve(ctx, "global", "nothing"); errCode(err) != CodeNotFound {
		t.Fatalf("Approve(missing) = %v", err)
	}
	if err := m.Remove(ctx, "dev", "files"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, "dev", "files"); errCode(err) != CodeNotFound {
		t.Fatalf("Get after Remove = %v", err)
	}
}

func TestMcpServiceSandboxEnabled(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.set.Mcp
	if _, err := m.AddRemote(ctx, McpRemoteRequest{Name: "github", URL: "https://api.example.com/mcp", Auth: "secret", Secret: "github"}); err != nil {
		t.Fatal(err)
	}
	// Off for one sandbox: a copy of the global definition, turned off.
	ch, err := m.SetEnabled(ctx, "dev", "github", false)
	if err != nil || ch.Server.Scope != "dev" || ch.Server.Enabled || ch.Server.AuthSecret != "github" || !strings.Contains(ch.Note, "copy") {
		t.Fatalf("SetEnabled(dev, off) = %+v, %v", ch, err)
	}
	if g, _ := m.Get(ctx, "global", "github"); !g.Enabled {
		t.Fatal("the global definition changed")
	}
	// On again: the copy goes away.
	ch, err = m.SetEnabled(ctx, "dev", "github", true)
	if err != nil || ch.Server.Scope != "global" || !ch.Server.Enabled || !strings.Contains(ch.Note, "again") {
		t.Fatalf("SetEnabled(dev, on) = %+v, %v", ch, err)
	}
	if _, err := m.Get(ctx, "dev", "github"); errCode(err) != CodeNotFound {
		t.Fatalf("the copy is still there: %v", err)
	}
	// On for a sandbox when the global definition is on: no change.
	ch, err = m.SetEnabled(ctx, "dev", "github", true)
	if err != nil || ch.Server.Scope != "global" || !strings.Contains(ch.Note, "global definition") {
		t.Fatalf("SetEnabled(dev, on) again = %+v, %v", ch, err)
	}
	// Off for all, then on for one sandbox only is not possible.
	if ch, err = m.SetEnabled(ctx, "global", "github", false); err != nil || ch.Server.Enabled {
		t.Fatalf("SetEnabled(global, off) = %+v, %v", ch, err)
	}
	if _, err := m.SetEnabled(ctx, "dev", "github", true); errCode(err) != CodeConflict {
		t.Fatalf("SetEnabled(dev, on) with the global off = %v", err)
	}
	// A copy of the global definition made when the global one is on
	// stays when the global one changed.
	if _, err := m.SetEnabled(ctx, "global", "github", true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetEnabled(ctx, "dev", "github", false); err != nil {
		t.Fatal(err)
	}
	e.srv.AddMCPServer(api.McpServer{Name: ptr("github"), Scope: ptr("global"), Transport: api.McpTransportHTTP, Url: ptr("https://new.example.com/mcp")})
	ch, err = m.SetEnabled(ctx, "dev", "github", true)
	if err != nil || ch.Server.Scope != "dev" || !ch.Server.Enabled {
		t.Fatalf("SetEnabled(dev, on) of a changed copy = %+v, %v", ch, err)
	}
	if _, err := m.SetEnabled(ctx, "dev", "nothing", false); errCode(err) != CodeNotFound {
		t.Fatalf("SetEnabled(missing) = %v", err)
	}
}

func TestMcpServiceLogin(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.set.Mcp
	if _, err := m.AddRemote(ctx, McpRemoteRequest{Name: "linear", URL: "https://mcp.linear.app/mcp", Auth: "oauth"}); err != nil {
		t.Fatal(err)
	}
	op, err := m.Login(ctx, "global", "linear", "manual")
	if err != nil || op.Kind != api.OperationKindMcpLogin || op.Login == nil || deref(op.Login.AuthorizeUrl) == "" {
		t.Fatalf("Login = %+v, %v", op, err)
	}
	// A wrong answer fails, and the error does not quote it.
	wrong := "http://127.0.0.1:4242/callback?code=secret-code-123&state=other"
	if _, err := m.SubmitLoginCode(ctx, op.Id, wrong); err == nil || strings.Contains(err.Error(), "secret-code-123") {
		t.Fatalf("SubmitLoginCode(wrong) = %v", err)
	}
	if _, err := m.SubmitLoginCode(ctx, op.Id, "good-code#"+clienttest.LoginState(op.Id)); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done, err := e.set.Sandbox.Wait(wctx, op.Id)
	if err != nil || done.State != api.OperationStateSucceeded {
		t.Fatalf("Wait = %+v, %v", done, err)
	}
	if srv, _ := m.Get(ctx, "global", "linear"); srv.AuthState != "oauth" {
		t.Fatalf("auth state = %q", srv.AuthState)
	}
	if err := m.Logout(ctx, "global", "linear"); err != nil {
		t.Fatal(err)
	}
	if srv, _ := m.Get(ctx, "global", "linear"); srv.AuthState != "login_needed" {
		t.Fatalf("auth state after Logout = %q", srv.AuthState)
	}

	// The browser login ends by itself; a cancel stops a login.
	op, err = m.Login(ctx, "global", "linear", "browser")
	if err != nil {
		t.Fatal(err)
	}
	if done, err := e.set.Sandbox.Wait(wctx, op.Id); err != nil || done.State != api.OperationStateSucceeded {
		t.Fatalf("Wait(browser) = %+v, %v", done, err)
	}
	op, err = m.Login(ctx, "global", "linear", "manual")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CancelLogin(ctx, op.Id); err != nil {
		t.Fatal(err)
	}

	// A server with no OAuth has no login.
	if _, err := m.AddRemote(ctx, McpRemoteRequest{Name: "plain", URL: "https://plain.example.com/mcp"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(ctx, "global", "plain", "manual"); errCode(err) != CodeInvalid {
		t.Fatalf("Login(plain) = %v", err)
	}
}

func TestMcpServiceLoginRemoteHost(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		c, err := client.New("ssh://user@sandpit.example.com")
		if err != nil {
			t.Fatal(err)
		}
		d.Client = c
	})
	if _, err := e.set.Mcp.Login(context.Background(), "global", "linear", "browser"); errCode(err) != CodeInvalid {
		t.Fatalf("Login(browser) with a remote daemon = %v", err)
	}
}

func TestMcpServiceSandbox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.set.Mcp
	sb := e.srv.AddSandbox(api.Sandbox{Name: "dev", State: api.SandboxStateRunning})
	if _, err := m.AddRemote(ctx, McpRemoteRequest{Name: "linear", URL: "https://mcp.linear.app/mcp"}); err != nil {
		t.Fatal(err)
	}
	e.srv.AddMCPServer(api.McpServer{Name: ptr("files"), Scope: ptr("dev"), Transport: api.McpTransportStdio, Command: ptr([]string{"files"})})
	now := time.Now().UTC().Truncate(time.Second)
	e.srv.SetMCPStatus("dev", api.McpServerStatus{
		Name: "files", State: api.McpServerStatusStateFailed, Error: ptr("bad\x1b[2J\u202etext"), LastCallAt: &now, Tools: 3,
	})
	e.srv.SetMCPTools("dev",
		api.McpTool{Name: "linear_search", Server: "global/linear", Allowed: true, Description: ptr("Search <b>issues</b>\x00" + strings.Repeat("x", 5000))},
		api.McpTool{Name: "files_rm", Server: "dev/files", UpstreamName: ptr("rm"), Allowed: false},
	)

	st, err := m.Sandbox(ctx, sb.Id, false)
	if err != nil || !st.Enabled || st.ToolsListed || len(st.Tools) != 0 || len(st.Servers) != 2 || st.GatewayURL == "" {
		t.Fatalf("Sandbox(no tools) = %+v, %v", st, err)
	}
	var files McpStatus
	for _, s := range st.Servers {
		if s.Name == "files" {
			files = s
		}
	}
	if files.State != "failed" || files.Tools != 3 || files.LastCallAt != now.Format(time.RFC3339) || files.Helper == "" {
		t.Fatalf("files = %+v", files)
	}
	checkText(t, "error", files.Error)

	// A stopped server has the last known result, with a cleaned error.
	e.srv.SetMCPStatus("dev", api.McpServerStatus{Name: "files", State: api.McpServerStatusStateStopped, LastResult: &api.McpServerResult{
		State: api.McpServerResultStateFailed, Error: ptr("bad\x1b[2J\u202etext"), At: now,
	}})
	if st, err = m.Sandbox(ctx, sb.Id, false); err != nil {
		t.Fatal(err)
	}
	for _, s := range st.Servers {
		if s.Name == "files" {
			files = s
		}
	}
	if r := files.LastResult; r == nil || r.State != "failed" || r.At != now.Format(time.RFC3339) {
		t.Fatalf("the last result of files = %+v", r)
	}
	checkText(t, "last error", files.LastResult.Error)

	st, err = m.Sandbox(ctx, "dev", true)
	if err != nil || !st.ToolsListed || len(st.Tools) != 2 {
		t.Fatalf("Sandbox(tools) = %+v, %v", st, err)
	}
	d := st.Tools[0].Description
	checkText(t, "description", d)
	if len(d) > MaxMcpDescription+3 || !strings.HasPrefix(d, "Search <b>issues</b>") || !strings.HasSuffix(d, "...") {
		t.Fatalf("description = %q (%d bytes)", d[:40], len(d))
	}
	if st.Tools[1].Allowed || st.Tools[1].UpstreamName != "rm" {
		t.Fatalf("tool = %+v", st.Tools[1])
	}
	if _, err := m.Sandbox(ctx, "missing", false); errCode(err) != CodeNotFound {
		t.Fatalf("Sandbox(missing) = %v", err)
	}
}

func TestCleanSandboxMcpLimits(t *testing.T) {
	in := &api.SandboxMcp{Enabled: true, GatewayUrl: "http://mcp.sandpit.internal/mcp"}
	for i := 0; i < MaxMcpStatus+10; i++ {
		in.Servers = append(in.Servers, api.McpServerStatus{Name: "s", State: api.McpServerStatusStateReady, Tools: -1})
	}
	var tools []api.McpTool
	for i := 0; i < MaxMcpTools+100; i++ {
		tools = append(tools, api.McpTool{Name: "t", Server: "global/s", Description: ptr("short")})
	}
	in.Tools = &tools
	out := cleanSandboxMcp(in)
	if len(out.Servers) != MaxMcpStatus || out.MoreServers != 10 || out.Servers[0].Tools != 0 {
		t.Fatalf("servers = %d, more %d", len(out.Servers), out.MoreServers)
	}
	if len(out.Tools) != MaxMcpTools || out.MoreTools != 100 {
		t.Fatalf("tools = %d, more %d", len(out.Tools), out.MoreTools)
	}

	// The text budget leaves out tools and counts them.
	tools = tools[:0]
	big := strings.Repeat("d", 8<<10)
	for i := 0; i < 1000; i++ {
		tools = append(tools, api.McpTool{Name: "t", Server: "global/s", Description: &big})
	}
	in = &api.SandboxMcp{Tools: &tools}
	out = cleanSandboxMcp(in)
	total := 0
	for _, tl := range out.Tools {
		total += len(tl.Name) + len(tl.Server) + len(tl.Description)
	}
	if total > MaxMcpText || out.MoreTools == 0 || len(out.Tools)+out.MoreTools != 1000 {
		t.Fatalf("text %d bytes, %d tools, more %d", total, len(out.Tools), out.MoreTools)
	}
	if got := cleanSandboxMcp(nil); got.Servers == nil || got.Tools == nil {
		t.Fatal("cleanSandboxMcp(nil) has nil lists")
	}
}

func TestCleanMcpServersLimits(t *testing.T) {
	var list []api.McpServer
	for i := 0; i < MaxMcpServers+5; i++ {
		list = append(list, api.McpServer{Name: ptr("s"), Transport: api.McpTransportHTTP})
	}
	out := cleanMcpServers(list)
	if len(out.Items) != MaxMcpServers || out.More != 5 {
		t.Fatalf("items %d, more %d", len(out.Items), out.More)
	}
	cmd := make([]string, 500)
	for i := range cmd {
		cmd[i] = strings.Repeat("a", 2000)
	}
	one := cleanMcpOne(&api.McpServer{Command: &cmd})
	if len(one.Command) != maxMcpList || len(one.Command[0]) != 2000 {
		t.Fatalf("command has %d items of %d bytes", len(one.Command), len(one.Command[0]))
	}
	// A definition that does not fit is not complete, so Get refuses it.
	if _, ok := cleanMcpServer(&api.McpServer{Command: &cmd}, &textBudget{left: MaxMcpText}); ok {
		t.Fatal("a command of 500 items fits")
	}
	// The approval shows each item of the program in full, up to the
	// limit of mcpdef.
	full := []string{"sh", "-c", strings.Repeat("b", mcpdef.MaxArg)}
	got, ok := cleanMcpServer(&api.McpServer{Command: &full}, &textBudget{left: MaxMcpText})
	if !ok || !reflect.DeepEqual(got.Command, full) {
		t.Fatalf("the program is %d items, ok %v", len(got.Command), ok)
	}
	long := []string{strings.Repeat("c", mcpdef.MaxArg+100)}
	if c := cleanMcpOne(&api.McpServer{Command: &long}).Command; len(c) != 1 || len(c[0]) != maxMcpArg+3 {
		t.Fatalf("a long item is cut to %d bytes", len(c[0]))
	}
	if cleanMcpOne(nil).Name != "" {
		t.Fatal("cleanMcpOne(nil)")
	}
}

func TestScrubCode(t *testing.T) {
	for _, c := range []struct {
		answer string
		parts  []string
	}{
		{"http://127.0.0.1:1/callback?code=abcd1234&state=xyz", []string{"abcd1234"}},
		{"?code=ab%2Fcd&state=s", []string{"ab%2Fcd", "ab/cd"}},
		{"state=s&code=longcode", []string{"longcode"}},
		{"CODE1234#STATE", []string{"CODE1234"}},
		{"abc", nil},
	} {
		parts := answerParts(c.answer)
		for _, p := range c.parts {
			found := false
			for _, q := range parts {
				found = found || q == p
			}
			if !found {
				t.Errorf("answerParts(%q) = %q, want %q in it", c.answer, parts, p)
			}
		}
		for _, q := range parts {
			if len(q) < 4 {
				t.Errorf("answerParts(%q) has the short part %q", c.answer, q)
			}
		}
	}
	err := scrubCode(&client.Error{Status: 400, Code: CodeInvalid, Message: "bad code abcd1234"}, "http://x/?code=abcd1234&state=s")
	if e := AsError(err); e.Message != "the daemon refused the answer" || e.Code != CodeInvalid {
		t.Fatalf("scrubCode = %+v", e)
	}
	if err := scrubCode(&client.Error{Status: 400, Code: CodeInvalid, Message: "the code is for another login"}, "x#abcdefgh"); AsError(err).Message != "the code is for another login" {
		t.Fatalf("scrubCode changed a clean error: %v", err)
	}
	if scrubCode(nil, "x") != nil {
		t.Fatal("scrubCode(nil)")
	}
}
