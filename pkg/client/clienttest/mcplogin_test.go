package clienttest

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// oauthServer is a remote definition with an OAuth login.
func oauthServer() api.McpServerSpec {
	return api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example.com/mcp"),
		Auth: &api.McpAuth{Oauth: ptr(true)}}
}

// mcpAuthStateOf returns the auth state of a definition.
func mcpAuthStateOf(t *testing.T, c *client.Client, scope, name string) api.McpServerAuthState {
	t.Helper()
	got, err := c.MCPServer(context.Background(), scope, name)
	if err != nil {
		t.Fatal(err)
	}
	return deref(got.AuthState)
}

func TestMCPLoginBrowser(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := c.PutMCPServer(ctx, "global", "notes", oauthServer()); err != nil {
		t.Fatal(err)
	}
	box := srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	if got := mcpAuthStateOf(t, c, "global", "notes"); got != api.McpServerAuthStateLoginNeeded {
		t.Fatalf("auth state before the login %s", got)
	}

	op, err := c.StartMCPLogin(ctx, "global", "notes", api.McpLoginRequest{Method: api.McpLoginRequestMethodBrowser})
	if err != nil {
		t.Fatal(err)
	}
	l := op.Login
	if op.Kind != api.OperationKindMcpLogin || op.State != api.OperationStateRunning || deref(op.Target) != "global/notes" ||
		l == nil || l.Method != api.SecretLoginMethodBrowser || l.Scope != "global" || l.Service != "notes" ||
		l.ExpiresAt == nil || !strings.HasPrefix(deref(l.RedirectUri), "http://127.0.0.1:") {
		t.Fatalf("operation %+v, login %+v", op, l)
	}
	u, err := url.Parse(deref(l.AuthorizeUrl))
	if err != nil || u.Scheme != "https" || u.Query().Get("state") != LoginState(op.Id) {
		t.Fatalf("authorize URL %q", deref(l.AuthorizeUrl))
	}
	done, err := c.Wait(ctx, op.Id)
	if err != nil || done.State != api.OperationStateSucceeded {
		t.Fatalf("wait %+v, %v", done, err)
	}
	if got := mcpAuthStateOf(t, c, "global", "notes"); got != api.McpServerAuthStateOauth {
		t.Errorf("auth state after the login %s", got)
	}
	st, err := c.SandboxMCP(ctx, box.Id, false)
	if err != nil || len(st.Servers) != 1 || st.Servers[0].State != api.McpServerStatusStateReady {
		t.Errorf("sandbox MCP %+v, %v", st, err)
	}

	// A change of the URL needs a new login.
	spec := oauthServer()
	spec.Url = ptr("https://mcp.example.com/v2/mcp")
	if _, err := c.PutMCPServer(ctx, "global", "notes", spec); err != nil {
		t.Fatal(err)
	}
	if got := mcpAuthStateOf(t, c, "global", "notes"); got != api.McpServerAuthStateLoginNeeded {
		t.Errorf("auth state after a change of the URL %s", got)
	}
	if st, err = c.SandboxMCP(ctx, box.Id, false); err != nil || st.Servers[0].State != api.McpServerStatusStateNeedsLogin {
		t.Errorf("sandbox MCP %+v, %v", st, err)
	}

	// DELETE removes the login, and a server with no login also gives
	// 204.
	op, err = c.StartMCPLogin(ctx, "global", "notes", api.McpLoginRequest{Method: api.McpLoginRequestMethodBrowser})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if got := mcpAuthStateOf(t, c, "global", "notes"); got != api.McpServerAuthStateOauth {
		t.Fatalf("auth state after the second login %s", got)
	}
	for range 2 {
		if err := c.DeleteMCPLogin(ctx, "global", "notes"); err != nil {
			t.Fatal(err)
		}
	}
	if got := mcpAuthStateOf(t, c, "global", "notes"); got != api.McpServerAuthStateLoginNeeded {
		t.Errorf("auth state after DELETE %s", got)
	}

	// The removal of the definition removes its login.
	op, err = c.StartMCPLogin(ctx, "global", "notes", api.McpLoginRequest{Method: api.McpLoginRequestMethodBrowser})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteMCPServer(ctx, "global", "notes"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutMCPServer(ctx, "global", "notes", oauthServer()); err != nil {
		t.Fatal(err)
	}
	if got := mcpAuthStateOf(t, c, "global", "notes"); got != api.McpServerAuthStateLoginNeeded {
		t.Errorf("auth state of a new definition %s", got)
	}

	// An MCP login publishes no oauth.login event.
	srv.Lock()
	defer srv.Unlock()
	for _, ev := range srv.events {
		if ev.Type == "oauth.login" {
			t.Errorf("event %+v", ev)
		}
	}
}

func TestMCPLoginManual(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	if _, err := c.PutMCPServer(ctx, "sandbox:box", "notes", oauthServer()); err != nil {
		t.Fatal(err)
	}
	op, err := c.StartMCPLogin(ctx, "box", "notes", api.McpLoginRequest{Method: api.McpLoginRequestMethodManual})
	if err != nil {
		t.Fatal(err)
	}
	if op.Login == nil || op.Login.Method != api.SecretLoginMethodManual || op.Login.Scope != "box" || deref(op.Target) != "box/notes" {
		t.Fatalf("operation %+v", op)
	}
	// The login waits for its answer.
	for range 3 {
		got, err := c.GetOperation(ctx, op.Id)
		if err != nil || got.State != api.OperationStateRunning {
			t.Fatalf("operation %+v, %v", got, err)
		}
	}
	for _, bad := range []string{"no-answer", "code=abc", "#" + LoginState(op.Id), "http://127.0.0.1:1/callback?state=" + LoginState(op.Id)} {
		_, err := c.SubmitOperationCode(ctx, op.Id, bad)
		expectMCPError(t, "answer "+bad, err, http.StatusBadRequest, "invalid_argument", "the answer is not valid")
	}
	_, err = c.SubmitOperationCode(ctx, op.Id, "code=abc&state=other")
	expectMCPError(t, "another state", err, http.StatusBadRequest, "invalid_argument", "for another login")

	answer := deref(op.Login.RedirectUri) + "?code=fake-code&state=" + LoginState(op.Id)
	got, err := c.SubmitOperationCode(ctx, op.Id, answer)
	if err != nil || got.Id != op.Id {
		t.Fatalf("submit %+v, %v", got, err)
	}
	_, err = c.SubmitOperationCode(ctx, op.Id, answer)
	expectMCPError(t, "second answer", err, http.StatusConflict, "conflict", "does not wait")
	if done, err := c.Wait(ctx, op.Id); err != nil || done.State != api.OperationStateSucceeded {
		t.Fatalf("wait %+v, %v", done, err)
	}
	if got := mcpAuthStateOf(t, c, "box", "notes"); got != api.McpServerAuthStateOauth {
		t.Errorf("auth state %s", got)
	}
	// A login that has ended does not take an answer.
	_, err = c.SubmitOperationCode(ctx, op.Id, answer)
	expectMCPError(t, "ended", err, http.StatusConflict, "conflict", "has ended")

	// The query alone and CODE#STATE also work.
	for _, form := range []string{"?code=c2&state=%s", "c3#%s"} {
		op, err := c.StartMCPLogin(ctx, "box", "notes", api.McpLoginRequest{Method: api.McpLoginRequestMethodManual})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.SubmitOperationCode(ctx, op.Id, strings.Replace(form, "%s", LoginState(op.Id), 1)); err != nil {
			t.Fatalf("form %s: %v", form, err)
		}
	}

	// A browser login does not take an answer.
	op, err = c.StartMCPLogin(ctx, "box", "notes", api.McpLoginRequest{Method: api.McpLoginRequestMethodBrowser})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.SubmitOperationCode(ctx, op.Id, "c#"+LoginState(op.Id))
	expectMCPError(t, "browser", err, http.StatusConflict, "conflict", "does not take a code")

	// A cancel ends a manual login.
	op, err = c.StartMCPLogin(ctx, "box", "notes", api.McpLoginRequest{Method: api.McpLoginRequestMethodManual})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelOperation(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	done, err := c.Wait(ctx, op.Id)
	if done == nil || done.State != api.OperationStateFailed || done.Error == nil || done.Error.Code != "conflict" {
		t.Errorf("cancelled %+v, %v", done, err)
	}
}

func TestMCPLoginErrors(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := c.PutMCPServer(ctx, "global", "notes", oauthServer()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutMCPServer(ctx, "global", "keyed", api.McpServerSpec{Transport: api.McpTransportHTTP,
		Url: ptr("https://mcp.example.com/mcp"), Auth: &api.McpAuth{Secret: ptr("token")}}); err != nil {
		t.Fatal(err)
	}
	// The checks of a definition refuse auth.oauth for a local server,
	// but the login checks it again.
	srv.AddMCPServer(api.McpServer{Name: ptr("local"), Scope: ptr("global"), Transport: api.McpTransportStdio,
		Command: &[]string{"notes-mcp"}, Auth: &api.McpAuth{Oauth: ptr(true)}})
	srv.AddMCPServer(api.McpServer{Name: ptr("plain"), Scope: ptr("global"), Transport: api.McpTransportHTTP,
		Url: ptr("http://mcp.example.com/mcp"), Auth: &api.McpAuth{Oauth: ptr(true)}})
	srv.AddMCPServer(api.McpServer{Name: ptr("waits"), Scope: ptr("global"), Transport: api.McpTransportHTTP,
		Url: ptr("https://mcp.example.com/mcp"), Auth: &api.McpAuth{Oauth: ptr(true)}, Approved: ptr(false)})
	browser := api.McpLoginRequest{Method: api.McpLoginRequestMethodBrowser}

	_, err := c.StartMCPLogin(ctx, "global", "none", browser)
	expectMCPError(t, "unknown server", err, http.StatusNotFound, "not_found", "global/none")
	_, err = c.StartMCPLogin(ctx, "global", "keyed", browser)
	expectMCPError(t, "secret auth", err, http.StatusBadRequest, "invalid_argument", "set auth.oauth")
	_, err = c.StartMCPLogin(ctx, "global", "local", browser)
	expectMCPError(t, "local server", err, http.StatusBadRequest, "invalid_argument", "local server")
	_, err = c.StartMCPLogin(ctx, "global", "plain", browser)
	expectMCPError(t, "http URL", err, http.StatusBadRequest, "invalid_argument", "https URL")
	_, err = c.StartMCPLogin(ctx, "global", "waits", browser)
	expectMCPError(t, "not approved", err, http.StatusConflict, "conflict", "waits for approval")
	_, err = c.StartMCPLogin(ctx, "global", "Bad Name", browser)
	expectMCPError(t, "bad name", err, http.StatusBadRequest, "invalid_argument", "")
	_, err = c.StartMCPLogin(ctx, "global", "notes", api.McpLoginRequest{Method: "device"})
	expectMCPError(t, "device", err, http.StatusBadRequest, "invalid_argument", "unknown login method")
	err = c.DeleteMCPLogin(ctx, "global", "none")
	expectMCPError(t, "delete unknown", err, http.StatusNotFound, "not_found", "global/none")
	err = c.DeleteMCPLogin(ctx, "system", "notes")
	expectMCPError(t, "delete system scope", err, http.StatusBadRequest, "invalid_argument", "")

	// FailLogin makes the login fail, and the server still needs a
	// login.
	srv.Lock()
	srv.FailLogin = &api.Error{Code: "unavailable", Message: "the authorisation server refused the login"}
	srv.Unlock()
	op, err := c.StartMCPLogin(ctx, "global", "notes", browser)
	if err != nil {
		t.Fatal(err)
	}
	done, err := c.Wait(ctx, op.Id)
	if done == nil || done.State != api.OperationStateFailed || err == nil {
		t.Errorf("failed login %+v, %v", done, err)
	}
	if got := mcpAuthStateOf(t, c, "global", "notes"); got != api.McpServerAuthStateLoginNeeded {
		t.Errorf("auth state %s", got)
	}

	// The same Idempotency-Key gives the same operation, and refuses
	// another request.
	srv.Lock()
	srv.FailLogin = nil
	srv.Unlock()
	kctx := client.WithIdempotencyKey(ctx, "mcp-login-key")
	first, err := c.StartMCPLogin(kctx, "global", "notes", browser)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.StartMCPLogin(kctx, "global", "notes", browser)
	if err != nil || again.Id != first.Id {
		t.Errorf("repeat %+v, %v", again, err)
	}
	_, err = c.StartMCPLogin(kctx, "global", "notes", api.McpLoginRequest{Method: api.McpLoginRequestMethodManual})
	expectMCPError(t, "key of another request", err, http.StatusConflict, "conflict", "Idempotency-Key")
}
