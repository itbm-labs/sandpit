package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/mcpgw"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The authorize URL of the fake MCP logins. It has the state value of the
// fake logins, which only the answers of the operation may show.
const fakeMCPAuthorizeURL = "https://auth.example.test/authorize?client_id=c&state=" + fakeState

// fakeMCPLogin is one login of fakeMCPLogins.
type fakeMCPLogin struct {
	info   oauth.HostLogin
	finish chan oauth.LoginResult
	taken  bool
}

// fakeMCPLogins is a fake MCPLoginService. A login ends when the test
// calls end, when a manual login gets its answer, or when its context
// ends.
type fakeMCPLogins struct {
	mu        sync.Mutex
	servers   map[string]bool
	serverErr error
	startErr  error
	logins    map[string]*fakeMCPLogin
	starts    []string
	codes     []string
	deletes   []string
	deleteErr error
}

func newFakeMCPLogins(servers ...string) *fakeMCPLogins {
	f := &fakeMCPLogins{servers: map[string]bool{}, logins: map[string]*fakeMCPLogin{}}
	for _, s := range servers {
		f.servers[s] = true
	}
	return f
}

func (f *fakeMCPLogins) LoginServer(scope, name string) (mcpdef.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.serverErr != nil {
		return mcpdef.Server{}, f.serverErr
	}
	norm, err := mcpdef.NormaliseScope(scope)
	if err != nil {
		return mcpdef.Server{}, fmt.Errorf("%w: %s", mcpdef.ErrInvalid, err.Error())
	}
	if !f.servers[norm+"/"+name] {
		return mcpdef.Server{}, fmt.Errorf("%w: %s/%s", mcpdef.ErrNotFound, norm, name)
	}
	return mcpdef.Server{Scope: norm, Name: name, Transport: mcpdef.TransportHTTP, URL: "https://mcp.example.test/mcp",
		Approved: true, Auth: mcpdef.Auth{OAuth: true}}, nil
}

func (f *fakeMCPLogins) StartLogin(ctx context.Context, scope, name string, method oauth.LoginMethod, id string) (*oauth.HostLogin, <-chan oauth.LoginResult, error) {
	srv, err := f.LoginServer(scope, name)
	if err != nil {
		return nil, nil, err
	}
	f.mu.Lock()
	f.starts = append(f.starts, srv.Key()+"/"+string(method)+"/"+id)
	err = f.startErr
	f.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	info := oauth.HostLogin{ID: id, Scope: srv.Scope, Service: srv.Name, Method: method, AuthorizeURL: fakeMCPAuthorizeURL,
		RedirectURI: "http://127.0.0.1:54546/callback", ExpiresAt: time.Date(2026, 12, 13, 12, 10, 0, 0, time.UTC)}
	l := &fakeMCPLogin{info: info, finish: make(chan oauth.LoginResult, 1)}
	results := make(chan oauth.LoginResult, 1)
	f.mu.Lock()
	f.logins[id] = l
	f.mu.Unlock()
	go func() {
		var res oauth.LoginResult
		select {
		case res = <-l.finish:
		case <-ctx.Done():
			res = oauth.LoginResult{Err: oauth.ErrLoginCancelled}
		}
		f.mu.Lock()
		delete(f.logins, id)
		f.mu.Unlock()
		results <- res
	}()
	c := info
	return &c, results, nil
}

func (f *fakeMCPLogins) SubmitLoginCode(id, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.logins[id]
	switch {
	case l == nil:
		return oauth.ErrHostLoginNotFound
	case l.info.Method != oauth.LoginManual || l.taken:
		return oauth.ErrNoCodeWanted
	case !strings.Contains(code, "code=") || !strings.Contains(code, "state="):
		return fmt.Errorf("%w: give the full address", oauth.ErrManualCode)
	case !strings.Contains(code, "state="+fakeState):
		return oauth.ErrStateMismatch
	}
	l.taken = true
	f.codes = append(f.codes, code)
	l.finish <- oauth.LoginResult{}
	return nil
}

func (f *fakeMCPLogins) DeleteLogin(_ context.Context, scope, name string) error {
	srv, err := f.LoginServer(scope, name)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, srv.Key())
	return f.deleteErr
}

// end ends the login id with res.
func (f *fakeMCPLogins) end(t *testing.T, id string, res oauth.LoginResult) {
	t.Helper()
	f.mu.Lock()
	l := f.logins[id]
	f.mu.Unlock()
	if l == nil {
		t.Fatalf("no login %s", id)
	}
	l.finish <- res
}

func (f *fakeMCPLogins) set(fn func(f *fakeMCPLogins)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeMCPLogins) startList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts)
}

var _ MCPLoginService = (*fakeMCPLogins)(nil)

// mcpLoginHarness is a harness with the fake manager and the fake MCP
// logins.
type mcpLoginHarness struct {
	*loginHarness
	mcp *fakeMCPLogins
}

func newMCPLoginHarness(t *testing.T) *mcpLoginHarness {
	t.Helper()
	f := newFakeMCPLogins("global/notes", "box/notes")
	h := newHarness(t, func(o *Options) { o.MCPLogins = f })
	m := h.withFakeManager()
	evs, unsub := h.bus.Subscribe(events.Filter{Types: []string{events.TypeOAuthLogin}})
	t.Cleanup(func() {
		m.stopHostOps()
		unsub()
	})
	return &mcpLoginHarness{loginHarness: &loginHarness{harness: h, mgr: m, evs: evs}, mcp: f}
}

// startMCP starts a login and checks the 202 answer.
func (h *mcpLoginHarness) startMCP(scope, name, method string, hdr ...string) api.Operation {
	h.t.Helper()
	var op api.Operation
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/mcp/servers/"+scope+"/"+name+"/login", map[string]string{"method": method}, &op, hdr...)
	if op.Kind != api.OperationKindMcpLogin || op.Login == nil || op.State != api.OperationStateRunning || op.FinishedAt != nil {
		h.t.Fatalf("operation %+v", op)
	}
	return op
}

// checkClean checks that no log line, no answer but the answers of the
// operation, and no event has a secret of the fake logins.
func (h *mcpLoginHarness) checkClean() {
	h.t.Helper()
	checkNoSecret(h.t, "the log", h.logs.String(), "code=")
	s := strings.ReplaceAll(string(h.allBodies()), fakeMCPAuthorizeURL, "")
	s = strings.ReplaceAll(s, strings.ReplaceAll(fakeMCPAuthorizeURL, "&", `\u0026`), "")
	checkNoSecret(h.t, "the answers", s, "code=")
	select {
	case ev := <-h.evs:
		h.t.Errorf("an MCP login published the event %+v", ev)
	default:
	}
}

func TestMCPLoginManual(t *testing.T) {
	h := newMCPLoginHarness(t)
	op := h.startMCP("global", "notes", "manual", "Idempotency-Key", "mcp-login-1")
	l := op.Login
	if deref(op.Target) != "global/notes" || l.Method != api.SecretLoginMethodManual || l.Scope != "global" || l.Service != "notes" ||
		deref(l.AuthorizeUrl) != fakeMCPAuthorizeURL || deref(l.RedirectUri) != "http://127.0.0.1:54546/callback" || l.ExpiresAt == nil {
		t.Fatalf("operation %+v, login %+v", op, l)
	}
	if got := h.mcp.startList(); !slices.Equal(got, []string{"global/notes/manual/" + op.Id}) {
		t.Fatalf("starts %q", got)
	}
	// The same key and body give the same operation, and no new login.
	var again api.Operation
	resp := h.expect(http.StatusAccepted, http.MethodPost, "/v1/mcp/servers/global/notes/login", map[string]string{"method": "manual"},
		&again, "Idempotency-Key", "mcp-login-1")
	if again.Id != op.Id || resp.Header.Get("Idempotent-Replayed") != "true" || len(h.mcp.startList()) != 1 {
		t.Errorf("replay %s (%q)", again.Id, resp.Header.Get("Idempotent-Replayed"))
	}

	answer := "http://127.0.0.1:54546/callback?code=AUTH-CODE-SECRET-1&state=" + fakeState
	path := "/v1/operations/" + op.Id + "/code"
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, path, map[string]string{"code": "AUTH-CODE-SECRET-2"})
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, path,
		map[string]string{"code": "http://127.0.0.1:54546/callback?code=AUTH-CODE-SECRET-3&state=other"})
	var sub api.Operation
	h.expect(http.StatusOK, http.MethodPost, path, map[string]string{"code": answer}, &sub)
	if sub.Id != op.Id || sub.Kind != api.OperationKindMcpLogin {
		t.Errorf("code answer %+v", sub)
	}
	end := h.waitEnd(op.Id)
	if end.State != api.OperationStateSucceeded || end.Error != nil {
		t.Errorf("end %+v", end)
	}
	e := h.expectError(http.StatusConflict, "conflict", http.MethodPost, path, map[string]string{"code": answer})
	if !strings.Contains(e.Message, "has ended") || deref(e.Hint) != "Start the login again: sandpit mcp login notes" {
		t.Errorf("code after the end %+v", e)
	}
	h.mcp.mu.Lock()
	codes := slices.Clone(h.mcp.codes)
	h.mcp.mu.Unlock()
	if !slices.Equal(codes, []string{answer}) {
		t.Errorf("codes %d", len(codes))
	}
	h.checkClean()
}

func TestMCPLoginBrowser(t *testing.T) {
	h := newMCPLoginHarness(t)
	op := h.startMCP("sandbox:box", "notes", "browser")
	if deref(op.Target) != "box/notes" || op.Login.Scope != "box" || op.Login.Method != api.SecretLoginMethodBrowser {
		t.Fatalf("operation %+v", op)
	}
	e := h.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/operations/"+op.Id+"/code",
		map[string]string{"code": "c#" + fakeState})
	if !strings.Contains(e.Message, "browser") {
		t.Errorf("code for a browser login %+v", e)
	}
	h.mcp.end(t, op.Id, oauth.LoginResult{})
	if end := h.waitEnd(op.Id); end.State != api.OperationStateSucceeded {
		t.Errorf("end %+v", end)
	}

	// A login that fails.
	op = h.startMCP("box", "notes", "browser")
	h.mcp.end(t, op.Id, oauth.LoginResult{Err: errors.New("the authorisation server refused the request: access_denied")})
	end := h.waitEnd(op.Id)
	if end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "unavailable" ||
		!strings.Contains(end.Error.Message, "access_denied") || deref(end.Error.Hint) != "Start the login again: sandpit mcp login notes --sandbox box" {
		t.Errorf("failed login %+v %+v", end, end.Error)
	}
	// A login that times out.
	op = h.startMCP("global", "notes", "browser")
	h.mcp.end(t, op.Id, oauth.LoginResult{Err: oauth.ErrLoginTimeout})
	if end := h.waitEnd(op.Id); end.State != api.OperationStateFailed || end.Error.Code != "conflict" {
		t.Errorf("timeout %+v", end)
	}
	h.checkClean()
}

func TestMCPLoginCancel(t *testing.T) {
	h := newMCPLoginHarness(t)
	op := h.startMCP("global", "notes", "manual")
	var c api.Operation
	h.expect(http.StatusAccepted, http.MethodDelete, "/v1/operations/"+op.Id, nil, &c)
	end := h.waitEnd(op.Id)
	if end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "conflict" ||
		end.Error.Message != "the operation was cancelled" {
		t.Errorf("cancelled %+v %+v", end, end.Error)
	}
	h.checkClean()
}

func TestMCPLoginErrors(t *testing.T) {
	h := newMCPLoginHarness(t)
	base := "/v1/mcp/servers/global/notes/login"
	browser := map[string]string{"method": "browser"}

	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, base, map[string]string{"method": "device"})
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, base, map[string]string{"method": "browser", "other": "x"})
	h.expectError(http.StatusNotFound, "not_found", http.MethodPost, "/v1/mcp/servers/global/none/login", browser)

	for _, tc := range []struct {
		err    error
		status int
		code   string
		hint   string
	}{
		{fmt.Errorf("%w: the MCP server global/notes has no OAuth login", mcpdef.ErrInvalid), http.StatusBadRequest, "invalid_argument", ""},
		{fmt.Errorf("%w; approve it", mcpgw.ErrNotApproved), http.StatusConflict, "conflict", "Approve the server first: sandpit mcp approve notes"},
		{mcpgw.ErrOAuthUnavailable, http.StatusServiceUnavailable, "unavailable", ""},
	} {
		h.mcp.set(func(f *fakeMCPLogins) { f.serverErr = tc.err })
		e := h.expectError(tc.status, tc.code, http.MethodPost, base, browser)
		if deref(e.Hint) != tc.hint {
			t.Errorf("%v: hint %q", tc.err, deref(e.Hint))
		}
	}
	h.mcp.set(func(f *fakeMCPLogins) { f.serverErr = nil })

	// An error of the start fails the request and the operation.
	for _, tc := range []struct {
		err    error
		status int
		code   string
		hint   string
	}{
		{oauth.ErrPortInUse, http.StatusConflict, "conflict", "manual login"},
		{mcpgw.ErrOAuthUnavailable, http.StatusServiceUnavailable, "unavailable", ""},
		{errors.New("the OAuth request to mcp.example.test failed: cannot connect"), http.StatusServiceUnavailable, "unavailable",
			"sandpit mcp login notes"},
	} {
		h.mcp.set(func(f *fakeMCPLogins) { f.startErr = tc.err })
		e := h.expectError(tc.status, tc.code, http.MethodPost, base, browser)
		if !strings.Contains(deref(e.Hint), tc.hint) {
			t.Errorf("%v: hint %q", tc.err, deref(e.Hint))
		}
	}
	h.mcp.set(func(f *fakeMCPLogins) { f.startErr = nil })
	// The operations end with the error.
	failed := 0
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		h.mgr.mu.Lock()
		failed = 0
		for _, op := range h.mgr.ops {
			if op.Kind == sandbox.OpMCPLogin && !op.FinishedAt.IsZero() && op.Err != nil {
				failed++
			}
		}
		h.mgr.mu.Unlock()
		if failed == 3 {
			break
		}
	}
	if failed != 3 {
		t.Errorf("%d failed operations, want 3", failed)
	}

	// DELETE .../login.
	h.expect(http.StatusNoContent, http.MethodDelete, base, nil, nil)
	h.expect(http.StatusNoContent, http.MethodDelete, "/v1/mcp/servers/sandbox:box/notes/login", nil, nil)
	h.mcp.mu.Lock()
	deletes := slices.Clone(h.mcp.deletes)
	h.mcp.mu.Unlock()
	if !slices.Equal(deletes, []string{"global/notes", "box/notes"}) {
		t.Errorf("deletes %q", deletes)
	}
	h.expectError(http.StatusNotFound, "not_found", http.MethodDelete, "/v1/mcp/servers/global/none/login", nil)
	h.mcp.set(func(f *fakeMCPLogins) { f.deleteErr = errors.New("the secret store of the host does not answer") })
	h.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodDelete, base, nil)
	h.checkClean()
}

func TestMCPLoginNoService(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	t.Cleanup(m.stopHostOps)
	h.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodPost, "/v1/mcp/servers/global/notes/login",
		map[string]string{"method": "browser"})
	h.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodDelete, "/v1/mcp/servers/global/notes/login", nil)
	// With no OAuth manager and no MCP logins, no operation takes a code.
	op, err := m.RunHostOp(sandbox.OpMCPLogin, "global/notes", func(ctx context.Context, _ *sandbox.Operation) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	h.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodPost, "/v1/operations/"+op.ID+"/code",
		map[string]string{"code": "c#s"})
}

func TestMCPLoginSecretLoginOff(t *testing.T) {
	// MCP logins with no OAuth manager: a secret login takes no code.
	h := newMCPLoginHarness(t)
	op, err := h.mgr.RunHostOp(sandbox.OpSecretLogin, "global/anthropic", func(ctx context.Context, _ *sandbox.Operation) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	h.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodPost, "/v1/operations/"+op.ID+"/code",
		map[string]string{"code": "c#s"})
}

func TestMCPLoginRealGateway(t *testing.T) {
	// The real gateway with no OAuth login: the checks of the definition
	// run, and a start gives 503.
	h, _ := newMCPHarness(t)
	m := h.withFakeManager()
	t.Cleanup(m.stopHostOps)
	h.expect(http.StatusOK, http.MethodPut, "/v1/mcp/servers/global/notes", map[string]any{
		"transport": "http", "url": "https://mcp.example.test/mcp", "auth": map[string]any{"oauth": true}}, nil)
	h.expect(http.StatusOK, http.MethodPut, "/v1/mcp/servers/global/keyed", map[string]any{
		"transport": "http", "url": "https://mcp.example.test/mcp", "auth": map[string]any{"secret": "key"}}, nil)
	browser := map[string]string{"method": "browser"}

	e := h.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodPost, "/v1/mcp/servers/global/notes/login", browser)
	if !strings.Contains(e.Message, "not available") {
		t.Errorf("no OAuth: %+v", e)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/mcp/servers/global/keyed/login", browser)
	h.expectError(http.StatusNotFound, "not_found", http.MethodPost, "/v1/mcp/servers/global/none/login", browser)
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/mcp/servers/system/notes/login", browser)
	h.expect(http.StatusNoContent, http.MethodDelete, "/v1/mcp/servers/global/notes/login", nil, nil)
	h.expectError(http.StatusNotFound, "not_found", http.MethodDelete, "/v1/mcp/servers/global/none/login", nil)
}

func TestMCPCommand(t *testing.T) {
	for _, tc := range []struct{ scope, want string }{
		{"global", "sandpit mcp login notes"},
		{"", "sandpit mcp login notes"},
		{"box", "sandpit mcp login notes --sandbox box"},
		{"sandbox:box", "sandpit mcp login notes --sandbox box"},
	} {
		if got := mcpCommand("login", tc.scope, "notes"); got != tc.want {
			t.Errorf("%q: %q", tc.scope, got)
		}
	}
}
