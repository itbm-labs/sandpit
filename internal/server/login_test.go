package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/waittest"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The secrets of the fake logins. No log line, event or error may have
// them. The authorize URL has the state value: only the answers of the
// operation show it.
const (
	fakeState        = "STATE-SECRET-7f3a"
	fakeAuthorizeURL = "https://auth.example.test/oauth/authorize?client_id=c&state=" + fakeState
	fakeUserCode     = "USER-CODE-9k2m"
	fakeCode         = "AUTH-CODE-SECRET-5d1c#" + fakeState
)

// fakeHostOps holds the host operations of the fake manager.
type fakeHostOps struct {
	cancels map[string]context.CancelCauseFunc
	wg      sync.WaitGroup
	pushes  []sandbox.CredentialChange
	// pushed are the sandboxes of each PushCredential.
	pushed []sandbox.CredentialSandbox
}

// errFakeCancelled is the cause of a cancel of the fake manager.
var errFakeCancelled = errors.New("the operation was cancelled")

// RunHostOp runs fn as sandbox.Manager does: a cancel ends the context,
// and an error after a cancel fails with conflict.
func (m *fakeManager) RunHostOp(kind, target string, fn func(ctx context.Context, op *sandbox.Operation) error) (*sandbox.Operation, error) {
	if err := m.check("RunHostOp"); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	m.mu.Lock()
	op := m.newOp(kind, target, nil)
	if m.host.cancels == nil {
		m.host.cancels = map[string]context.CancelCauseFunc{}
	}
	m.host.cancels[op.ID] = cancel
	m.host.wg.Add(1)
	m.mu.Unlock()
	arg := *op
	go func() {
		defer m.host.wg.Done()
		defer cancel(nil)
		err := fn(ctx, &arg)
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.host.cancels, op.ID)
		o := m.ops[op.ID]
		o.FinishedAt = time.Now().UTC()
		switch {
		case err != nil && errors.Is(context.Cause(ctx), errFakeCancelled):
			o.State = sandbox.OpFailed
			o.Err = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the operation was cancelled"}
		case err != nil:
			var xerr *sandbox.Error
			if !errors.As(err, &xerr) {
				xerr = &sandbox.Error{Code: sandbox.CodeInternal, Message: err.Error()}
			}
			o.State = sandbox.OpFailed
			o.Err = xerr
		default:
			o.State = sandbox.OpSucceeded
		}
	}()
	return op, nil
}

func (m *fakeManager) CancelOperation(id string) (*sandbox.Operation, error) {
	if err := m.check("CancelOperation"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.ops[id]
	switch {
	case op == nil:
		return nil, notFoundErr("operation", id)
	case !op.FinishedAt.IsZero():
		return nil, &sandbox.Error{Code: sandbox.CodeConflict, Message: "operation " + id + " has ended, so it cannot be cancelled"}
	case (op.Kind != sandbox.OpSecretLogin && op.Kind != sandbox.OpMCPLogin) || m.host.cancels[id] == nil:
		return nil, &sandbox.Error{Code: sandbox.CodeConflict, Message: "an operation of the kind " + op.Kind + " cannot be cancelled"}
	}
	m.host.cancels[id](errFakeCancelled)
	c := *op
	return &c, nil
}

func (m *fakeManager) SetOperationLogin(id string, l *oauth.HostLogin) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.ops[id]
	switch {
	case op == nil:
		return notFoundErr("operation", id)
	case op.Kind != sandbox.OpSecretLogin && op.Kind != sandbox.OpMCPLogin:
		return &sandbox.Error{Code: sandbox.CodeInvalid, Message: "not a login"}
	case !op.FinishedAt.IsZero():
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: "ended"}
	}
	c := *l
	op.Login = &c
	return nil
}

func (m *fakeManager) SetOperationSandboxes(id string, list []sandbox.CredentialSandbox) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.ops[id]
	if op == nil {
		return notFoundErr("operation", id)
	}
	op.Sandboxes = slices.Clone(list)
	return nil
}

func (m *fakeManager) PushCredential(_ context.Context, c sandbox.CredentialChange) []sandbox.CredentialSandbox {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.host.pushes = append(m.host.pushes, c)
	return slices.Clone(m.host.pushed)
}

// pushes returns the credentials that the server gave to the sandboxes, as
// "scope/name", with "custom:" before a custom secret and the old variables
// after it.
func (m *fakeManager) pushes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range m.host.pushes {
		s := c.Scope + "/" + c.Name
		if c.Custom {
			s = "custom:" + s
		}
		out = append(out, strings.Join(append([]string{s}, c.OldVars...), " "))
	}
	return out
}

// setPushed sets the sandboxes that use each credential, and forgets the
// pushes of before.
func (m *fakeManager) setPushed(list ...sandbox.CredentialSandbox) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.host.pushed, m.host.pushes = list, nil
}

// stopHostOps cancels the host operations and waits for their ends.
func (m *fakeManager) stopHostOps() {
	m.mu.Lock()
	for _, c := range m.host.cancels {
		c(errors.New("the test ended"))
	}
	m.mu.Unlock()
	m.host.wg.Wait()
}

// fakeLogin is one login of fakeLogins.
type fakeLogin struct {
	info   oauth.HostLogin
	finish chan oauth.LoginResult
	taken  bool
}

// fakeLogins is a fake oauth.Manager. A login ends when the test calls
// end, when a manual login gets its code, or when its context ends.
type fakeLogins struct {
	mu        sync.Mutex
	starts    []string
	startErr  error
	logins    map[string]*fakeLogin
	codes     []string
	submitErr error
	removes   []string
	removeErr error
	store     secrets.Store
	// gate, when not nil, holds each start until it closes.
	gate chan struct{}
}

func (f *fakeLogins) StartHostLoginWith(ctx context.Context, scope, service string, method oauth.LoginMethod, o oauth.HostLoginOptions) (*oauth.HostLogin, <-chan oauth.LoginResult, error) {
	f.mu.Lock()
	f.starts = append(f.starts, scope+"/"+service+"/"+string(method)+"/"+o.ID)
	err, gate := f.startErr, f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, nil, err
	}
	// As the real manager: the provider must have the method.
	if p, ok := oauth.LookupProvider(service); !ok || !p.HasLoginMethod(method) {
		return nil, nil, oauth.ErrMethodNotSupported
	}
	info := oauth.HostLogin{ID: o.ID, Scope: scope, Service: service, Method: method,
		ExpiresAt: time.Date(2026, 12, 13, 12, 10, 0, 0, time.UTC)}
	switch method {
	case oauth.LoginDevice:
		info.UserCode = fakeUserCode
		info.VerificationURI = "https://auth.example.test/codex/device"
	case oauth.LoginManual:
		info.AuthorizeURL = fakeAuthorizeURL
		info.RedirectURI = "https://auth.example.test/oauth/code/callback"
	default:
		info.AuthorizeURL = fakeAuthorizeURL
		info.RedirectURI = "http://localhost:54545/callback"
	}
	l := &fakeLogin{info: info, finish: make(chan oauth.LoginResult, 1)}
	results := make(chan oauth.LoginResult, 1)
	f.mu.Lock()
	f.logins[o.ID] = l
	f.mu.Unlock()
	go func() {
		var res oauth.LoginResult
		select {
		case res = <-l.finish:
		case <-ctx.Done():
			res = oauth.LoginResult{Err: oauth.ErrLoginCancelled}
		}
		f.mu.Lock()
		delete(f.logins, o.ID)
		f.mu.Unlock()
		results <- res
	}()
	c := info
	return &c, results, nil
}

func (f *fakeLogins) SubmitCode(id, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submitErr != nil {
		return f.submitErr
	}
	l := f.logins[id]
	switch {
	case l == nil:
		return oauth.ErrHostLoginNotFound
	case l.info.Method != oauth.LoginManual || l.taken:
		return oauth.ErrNoCodeWanted
	}
	// The checks of the real manager: the form CODE#STATE and the state
	// value of the login.
	c, st, ok := strings.Cut(code, "#")
	switch {
	case !ok || c == "" || st == "":
		return oauth.ErrManualCode
	case st != fakeState:
		return oauth.ErrStateMismatch
	}
	l.taken = true
	f.codes = append(f.codes, code)
	l.finish <- oauth.LoginResult{Account: oauth.Account{Email: "user@example.com"}}
	return nil
}

func (f *fakeLogins) RemoveRecord(_ context.Context, scope, service string) error {
	f.mu.Lock()
	f.removes = append(f.removes, scope+"/"+service)
	err := f.removeErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.store.Delete(scope, service)
}

// end ends the login id with res.
func (f *fakeLogins) end(t *testing.T, id string, res oauth.LoginResult) {
	t.Helper()
	f.mu.Lock()
	l := f.logins[id]
	f.mu.Unlock()
	if l == nil {
		t.Fatalf("no login %s", id)
	}
	l.finish <- res
}

func (f *fakeLogins) startList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts)
}

// loginHarness is a harness with the fake manager and the fake logins.
type loginHarness struct {
	*harness
	mgr    *fakeManager
	logins *fakeLogins
	evs    <-chan events.Event
}

func newLoginHarness(t *testing.T) *loginHarness {
	t.Helper()
	h := newHarness(t)
	m := h.withFakeManager()
	fl := &fakeLogins{logins: map[string]*fakeLogin{}, store: h.sec}
	h.srv.logins = fl
	evs, unsub := h.bus.Subscribe(events.Filter{Types: []string{events.TypeOAuthLogin}})
	t.Cleanup(func() {
		m.stopHostOps()
		unsub()
	})
	return &loginHarness{harness: h, mgr: m, logins: fl, evs: evs}
}

// start starts a login and checks the 202 answer.
func (h *loginHarness) start(scope, service, method string, hdr ...string) api.Operation {
	h.t.Helper()
	var op api.Operation
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/secrets/"+scope+"/"+service+"/login", map[string]string{"method": method}, &op, hdr...)
	if op.Kind != api.OperationKindSecretLogin || op.Target == nil || *op.Target != scope+"/"+service || op.Login == nil {
		h.t.Fatalf("operation %+v", op)
	}
	if op.State != api.OperationStateRunning || op.FinishedAt != nil {
		h.t.Fatalf("operation %+v is not running", op)
	}
	return op
}

// waitEnd waits until the operation ends.
func (h *loginHarness) waitEnd(id string) api.Operation {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var o api.Operation
		h.expect(http.StatusOK, http.MethodGet, "/v1/operations/"+id, nil, &o)
		if o.State == api.OperationStateSucceeded || o.State == api.OperationStateFailed {
			return o
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("operation %s did not end", id)
	return api.Operation{}
}

// event returns the next oauth.login event.
func (h *loginHarness) event() events.OAuthLogin {
	h.t.Helper()
	select {
	case ev := <-h.evs:
		d, ok := ev.Data.(events.OAuthLogin)
		if !ok {
			h.t.Fatalf("event data %T", ev.Data)
		}
		wantSB := d.Scope
		if wantSB == secrets.ScopeGlobal {
			wantSB = ""
		}
		if ev.Sandbox != wantSB {
			h.t.Errorf("event sandbox %q, want %q", ev.Sandbox, wantSB)
		}
		b, err := json.Marshal(d)
		if err != nil {
			h.t.Fatal(err)
		}
		checkNoSecret(h.t, "an oauth.login event", string(b))
		return d
	case <-time.After(5 * time.Second):
		h.t.Fatal("no oauth.login event")
	}
	return events.OAuthLogin{}
}

// withoutAuthURL returns the answers with no authorize URL, which only the
// answers of a login operation may have.
func withoutAuthURL(b []byte) string {
	s := strings.ReplaceAll(string(b), fakeAuthorizeURL, "")
	return strings.ReplaceAll(s, strings.ReplaceAll(fakeAuthorizeURL, "&", `\u0026`), "")
}

// checkNoSecret fails when s has a secret of the fake logins.
func checkNoSecret(t *testing.T, what, s string, extra ...string) {
	t.Helper()
	for _, x := range append([]string{fakeState, fakeUserCode, "AUTH-CODE-SECRET"}, extra...) {
		if strings.Contains(s, x) {
			t.Errorf("%s has the secret %q: %s", what, x, s)
		}
	}
}

func TestSecretLoginManual(t *testing.T) {
	h := newLoginHarness(t)
	op := h.start("global", "anthropic", "manual", "Idempotency-Key", "login-1")
	l := op.Login
	if l.Method != api.SecretLoginMethodManual || l.Scope != "global" || l.Service != "anthropic" ||
		l.AuthorizeUrl == nil || *l.AuthorizeUrl != fakeAuthorizeURL || l.RedirectUri == nil || l.ExpiresAt == nil ||
		l.UserCode != nil || l.AccountEmail != nil {
		t.Fatalf("login %+v", l)
	}
	if got := h.logins.startList(); !slices.Equal(got, []string{"global/anthropic/manual/" + op.Id}) {
		t.Fatalf("starts %q", got)
	}
	if ev := h.event(); ev.ID != op.Id || ev.Origin != events.OAuthOriginHost || ev.Scope != "global" || ev.Service != "anthropic" || ev.State != events.OAuthLoginStarted {
		t.Errorf("event %+v", ev)
	}

	// The same key and body give the same operation, and no new login.
	var again api.Operation
	resp := h.expect(http.StatusAccepted, http.MethodPost, "/v1/secrets/global/anthropic/login", map[string]string{"method": "manual"}, &again,
		"Idempotency-Key", "login-1")
	if again.Id != op.Id || resp.Header.Get("Idempotent-Replayed") != "true" {
		t.Errorf("replay %s (%q), want %s", again.Id, resp.Header.Get("Idempotent-Replayed"), op.Id)
	}
	if n := len(h.logins.startList()); n != 1 {
		t.Errorf("%d starts after the replay, want 1", n)
	}
	// The same key with another body gives 409.
	h.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/secrets/global/anthropic/login", map[string]string{"method": "browser"},
		"Idempotency-Key", "login-1")

	// The code completes the login.
	var sub api.Operation
	h.expect(http.StatusOK, http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": fakeCode}, &sub, "Idempotency-Key", "code-1")
	if sub.Id != op.Id || sub.Kind != api.OperationKindSecretLogin {
		t.Errorf("code answer %+v", sub)
	}
	end := h.waitEnd(op.Id)
	if end.State != api.OperationStateSucceeded || end.Login == nil || end.Login.AccountEmail == nil || *end.Login.AccountEmail != "user@example.com" {
		t.Fatalf("end %+v, login %+v", end, end.Login)
	}
	h.logins.mu.Lock()
	codes := slices.Clone(h.logins.codes)
	h.logins.mu.Unlock()
	if !slices.Equal(codes, []string{fakeCode}) {
		t.Errorf("codes %q", codes)
	}
	if ev := h.event(); ev.ID != op.Id || ev.State != events.OAuthLoginSucceeded || ev.AccountEmail != "user@example.com" || ev.Origin != events.OAuthOriginHost {
		t.Errorf("event %+v", ev)
	}
	// The sandboxes of the scope get the login.
	if got := h.mgr.pushes(); !slices.Equal(got, []string{"global/anthropic"}) {
		t.Errorf("pushes %q", got)
	}

	// The login has ended: a code gives 409.
	h.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": fakeCode})

	checkNoSecret(t, "the log", h.logs.String())
	checkNoSecret(t, "the answers", withoutAuthURL(h.allBodies()))
}

// TestSecretLoginClientGone checks that a client that goes away before the
// answer can send the request again with the same Idempotency-Key, and
// gets the same login: the repeated request does not start a new login.
func TestSecretLoginClientGone(t *testing.T) {
	h := newLoginHarness(t)
	gate := make(chan struct{})
	h.logins.mu.Lock()
	h.logins.gate = gate
	h.logins.mu.Unlock()

	send := func(ctx context.Context) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.ts.URL+"/v1/secrets/global/anthropic/login",
			strings.NewReader(`{"method":"manual"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "gone-1")
		return h.ts.Client().Do(req)
	}
	// gone closes when the server sees that the first client went away.
	gone := make(chan struct{})
	var once sync.Once
	handler := h.ts.Config.Handler
	h.ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { context.AfterFunc(r.Context(), func() { close(gone) }) })
		handler.ServeHTTP(w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		resp, err := send(ctx)
		if err == nil {
			resp.Body.Close()
		}
		first <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(h.logins.startList()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the login did not start")
		}
		time.Sleep(time.Millisecond)
	}
	// The client goes away while the login gets ready, and sends the
	// request again.
	cancel()
	if err := <-first; err == nil {
		t.Fatal("the first request did not stop")
	}
	again := make(chan *http.Response, 1)
	go func() {
		resp, err := send(context.Background())
		if err != nil {
			t.Error(err)
			resp = nil
		}
		again <- resp
	}()
	waittest.Blocked(t, 1, "server.(*idemEntry).wait")
	select {
	case <-gone:
	case <-time.After(waittest.Limit):
		t.Error("the server did not see that the first client went away")
	}
	close(gate)
	resp := <-again
	if resp == nil {
		t.FailNow()
	}
	defer resp.Body.Close()
	var op api.Operation
	if err := json.NewDecoder(resp.Body).Decode(&op); err != nil {
		t.Fatal(err)
	}
	starts := h.logins.startList()
	if resp.StatusCode != http.StatusAccepted || resp.Header.Get("Idempotent-Replayed") != "true" || len(starts) != 1 ||
		starts[0] != "global/anthropic/manual/"+op.Id {
		t.Errorf("status %d, replayed %q, operation %s, starts %q", resp.StatusCode, resp.Header.Get("Idempotent-Replayed"), op.Id, starts)
	}
	// The one login still runs, and a cancel ends it.
	h.expect(http.StatusAccepted, http.MethodDelete, "/v1/operations/"+op.Id, nil, nil)
	if end := h.waitEnd(op.Id); end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "conflict" {
		t.Errorf("end %+v", end)
	}
}

func TestSecretLoginBrowserAndDevice(t *testing.T) {
	h := newLoginHarness(t)
	h.mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "codex", State: sandbox.StateRunning})

	// A browser login in the scope of a sandbox.
	op := h.start("box", "openai", "browser")
	if l := op.Login; l.Method != api.SecretLoginMethodBrowser || l.Scope != "box" || l.AuthorizeUrl == nil || l.RedirectUri == nil {
		t.Fatalf("login %+v", l)
	}
	if ev := h.event(); ev.State != events.OAuthLoginStarted || ev.Scope != "box" {
		t.Errorf("event %+v", ev)
	}
	// A browser login takes no code.
	h.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": fakeCode})
	// The login fails.
	h.logins.end(t, op.Id, oauth.LoginResult{Err: errors.New("the token response of the OAuth provider is not valid")})
	end := h.waitEnd(op.Id)
	if end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "unavailable" ||
		!strings.Contains(end.Error.Message, "not valid") || end.Error.Hint == nil || !strings.Contains(*end.Error.Hint, "sandpit secret login openai") {
		t.Errorf("end %+v, error %+v", end, end.Error)
	}
	if ev := h.event(); ev.State != events.OAuthLoginFailed || !strings.Contains(ev.Error, "not valid") {
		t.Errorf("event %+v", ev)
	}
	if n := len(h.mgr.pushes()); n != 0 {
		t.Errorf("%d pushes after a failed login", n)
	}

	// A device login shows the user code, takes no code, and can be
	// cancelled.
	op = h.start("global", "openai", "device")
	if l := op.Login; l.Method != api.SecretLoginMethodDevice || l.UserCode == nil || *l.UserCode != fakeUserCode || l.VerificationUri == nil || l.AuthorizeUrl != nil {
		t.Fatalf("login %+v", l)
	}
	h.event()
	h.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": fakeCode})
	var c api.Operation
	h.expect(http.StatusAccepted, http.MethodDelete, "/v1/operations/"+op.Id, nil, &c)
	if c.Id != op.Id {
		t.Errorf("cancel answer %+v", c)
	}
	end = h.waitEnd(op.Id)
	if end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "conflict" || end.Error.Message != "the operation was cancelled" {
		t.Errorf("end %+v, error %+v", end, end.Error)
	}
	if ev := h.event(); ev.State != events.OAuthLoginCancelled {
		t.Errorf("event %+v", ev)
	}
	// An ended operation cannot be cancelled.
	h.expectError(http.StatusConflict, "conflict", http.MethodDelete, "/v1/operations/"+op.Id, nil)

	// A new login of the same service and scope replaces the login.
	op = h.start("global", "anthropic", "browser")
	h.event()
	h.logins.end(t, op.Id, oauth.LoginResult{Err: oauth.ErrLoginReplaced})
	end = h.waitEnd(op.Id)
	if end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "conflict" || !strings.Contains(end.Error.Message, "new login") {
		t.Errorf("end %+v, error %+v", end, end.Error)
	}
	if ev := h.event(); ev.State != events.OAuthLoginCancelled {
		t.Errorf("event %+v", ev)
	}

	// The login shows what the running sandboxes need.
	h.mgr.setPushed(sandbox.CredentialSandbox{Name: "box", Restart: sandbox.CredentialRestartAgent})
	op = h.start("box", "anthropic", "manual")
	h.event()
	h.expect(http.StatusOK, http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": fakeCode}, nil)
	end = h.waitEnd(op.Id)
	if end.State != api.OperationStateSucceeded {
		t.Errorf("end %+v, error %+v", end, end.Error)
	}
	if end.Login == nil || end.Login.Sandboxes == nil || !slices.Equal(*end.Login.Sandboxes, []api.CredentialSandbox{{Name: "box", Restart: api.CredentialRestartAgent}}) {
		t.Errorf("the login %+v", end.Login)
	}
	if got := h.mgr.pushes(); !slices.Equal(got, []string{"box/anthropic"}) {
		t.Errorf("pushes %q", got)
	}
	checkNoSecret(t, "the log", h.logs.String())
}

func TestSecretLoginStartErrors(t *testing.T) {
	h := newLoginHarness(t)
	post := func(status int, code, scope, service string, body any) api.Error {
		t.Helper()
		return h.expectError(status, code, http.MethodPost, "/v1/secrets/"+scope+"/"+service+"/login", body)
	}
	manual := map[string]string{"method": "manual"}
	post(http.StatusBadRequest, "invalid_argument", "global", "anthropic", map[string]string{"method": "pigeon"})
	post(http.StatusBadRequest, "invalid_argument", "global", "anthropic", map[string]string{})
	post(http.StatusBadRequest, "invalid_argument", "global", "anthropic", `{"method":"manual","extra":1}`)
	post(http.StatusBadRequest, "invalid_argument", "global", "nosuch", manual)
	if e := post(http.StatusBadRequest, "invalid_argument", "global", "github", manual); e.Hint == nil || !strings.Contains(*e.Hint, "sandpit secret set github") {
		t.Errorf("hint %v", e.Hint)
	}
	post(http.StatusBadRequest, "invalid_argument", "system", "anthropic", manual)
	post(http.StatusNotFound, "not_found", "nosuch", "anthropic", manual)
	if n := len(h.logins.startList()); n != 0 {
		t.Fatalf("%d starts after bad requests", n)
	}

	// The errors of the start.
	for _, tc := range []struct {
		err    error
		status int
		code   string
		hint   string
	}{
		{oauth.ErrPortInUse, http.StatusConflict, "conflict", "--method manual"},
		{oauth.ErrTooManyHostLogins, http.StatusConflict, "conflict", ""},
		{oauth.ErrMethodNotSupported, http.StatusBadRequest, "invalid_argument", "sandpit services"},
		{oauth.ErrNoOAuthLogin, http.StatusBadRequest, "invalid_argument", "sandpit services"},
		{errors.New("the device login answer of the OAuth provider is not valid"), http.StatusServiceUnavailable, "unavailable", "sandpit secret login anthropic"},
	} {
		h.logins.mu.Lock()
		h.logins.startErr = tc.err
		h.logins.mu.Unlock()
		e := post(tc.status, tc.code, "global", "anthropic", manual)
		if tc.hint != "" && (e.Hint == nil || !strings.Contains(*e.Hint, tc.hint)) {
			t.Errorf("%v: hint %v, want %q", tc.err, e.Hint, tc.hint)
		}
	}
	h.logins.mu.Lock()
	h.logins.startErr = nil
	h.logins.mu.Unlock()
	// The operations of the failed starts failed with the same errors.
	h.mgr.stopHostOps()
	h.mgr.mu.Lock()
	for _, op := range h.mgr.ops {
		if op.Kind == sandbox.OpSecretLogin && (op.State != sandbox.OpFailed || op.Err == nil) {
			t.Errorf("operation %+v of a failed start", op)
		}
	}
	h.mgr.mu.Unlock()

	// The manager cannot start the operation.
	h.mgr.mu.Lock()
	h.mgr.errs["RunHostOp"] = &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the daemon stops"}
	h.mgr.mu.Unlock()
	post(http.StatusServiceUnavailable, "unavailable", "global", "anthropic", manual)
	h.mgr.mu.Lock()
	delete(h.mgr.errs, "RunHostOp")
	h.mgr.mu.Unlock()

	// A sandbox that is removed while the login starts.
	h.mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude", State: sandbox.StateRemoving})
	if e := post(http.StatusNotFound, "not_found", "box", "anthropic", manual); !strings.Contains(e.Message, "was removed") {
		t.Errorf("message %q", e.Message)
	}

	// No OAuth manager, and no sandbox manager.
	h.srv.logins = nil
	post(http.StatusServiceUnavailable, "unavailable", "global", "anthropic", manual)
	h2 := newHarness(t)
	h2.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodPost, "/v1/secrets/global/anthropic/login", manual)
	h2.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodPost, "/v1/operations/op-1/code", map[string]string{"code": fakeCode})
	h2.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodDelete, "/v1/operations/op-1", nil)
}

func TestSubmitOperationCodeErrors(t *testing.T) {
	h := newLoginHarness(t)
	code := func(status int, errCode, id string, body any) api.Error {
		t.Helper()
		return h.expectError(status, errCode, http.MethodPost, "/v1/operations/"+id+"/code", body)
	}
	op := h.start("global", "anthropic", "manual")
	h.event()

	// The form of the code.
	code(http.StatusBadRequest, "invalid_argument", op.Id, map[string]string{"code": ""})
	long := strings.Repeat("A", oauth.MaxManualCode+1)
	code(http.StatusBadRequest, "invalid_argument", op.Id, map[string]string{"code": long})
	code(http.StatusBadRequest, "invalid_argument", op.Id, map[string]string{})
	// An unknown operation.
	code(http.StatusNotFound, "not_found", "op-nosuch", map[string]string{"code": fakeCode})

	// The errors of the OAuth manager.
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{oauth.ErrManualCode, http.StatusBadRequest, "invalid_argument"},
		{oauth.ErrStateMismatch, http.StatusBadRequest, "invalid_argument"},
		{oauth.ErrNoCodeWanted, http.StatusConflict, "conflict"},
		{oauth.ErrHostLoginNotFound, http.StatusConflict, "conflict"},
	} {
		h.logins.mu.Lock()
		h.logins.submitErr = tc.err
		h.logins.mu.Unlock()
		if e := code(tc.status, tc.code, op.Id, map[string]string{"code": fakeCode}); e.Message != tc.err.Error() {
			t.Errorf("message %q, want %q", e.Message, tc.err.Error())
		}
	}
	h.logins.mu.Lock()
	h.logins.submitErr = nil
	h.logins.mu.Unlock()

	// Another kind of operation.
	h.mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude", State: sandbox.StateRunning})
	start, err := h.mgr.Start(context.Background(), "box")
	if err != nil {
		t.Fatal(err)
	}
	code(http.StatusConflict, "conflict", start.ID, map[string]string{"code": fakeCode})

	// A login that is not ready.
	h.mgr.mu.Lock()
	notReady := h.mgr.newOp(sandbox.OpSecretLogin, "global/openai", nil)
	h.mgr.mu.Unlock()
	code(http.StatusConflict, "conflict", notReady.ID, map[string]string{"code": fakeCode})

	// The login still waits: the right code completes it.
	h.expect(http.StatusOK, http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": fakeCode}, nil)
	if end := h.waitEnd(op.Id); end.State != api.OperationStateSucceeded {
		t.Errorf("end %+v", end)
	}

	// No log line and no answer has a code.
	checkNoSecret(t, "the log", h.logs.String(), long)
	checkNoSecret(t, "the answers", withoutAuthURL(h.allBodies()), long)
}

func TestCancelOperationErrors(t *testing.T) {
	h := newLoginHarness(t)
	h.expectError(http.StatusNotFound, "not_found", http.MethodDelete, "/v1/operations/op-nosuch", nil)
	h.mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude", State: sandbox.StateRunning})
	start, err := h.mgr.Start(context.Background(), "box")
	if err != nil {
		t.Fatal(err)
	}
	h.expectError(http.StatusConflict, "conflict", http.MethodDelete, "/v1/operations/"+start.ID, nil)

	// A cancel of a manual login that waits for a code.
	op := h.start("global", "anthropic", "manual")
	h.event()
	h.expect(http.StatusAccepted, http.MethodDelete, "/v1/operations/"+op.Id, nil, nil)
	end := h.waitEnd(op.Id)
	if end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "conflict" || end.Error.Message != "the operation was cancelled" {
		t.Errorf("end %+v, error %+v", end, end.Error)
	}
	h.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": fakeCode})
	h.expectError(http.StatusConflict, "conflict", http.MethodDelete, "/v1/operations/"+op.Id, nil)
	if n := len(h.mgr.pushes()); n != 0 {
		t.Errorf("%d pushes after a cancel", n)
	}
}

func TestLoginConversions(t *testing.T) {
	exp := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	l := apiSecretLogin(&oauth.HostLogin{ID: "op-1", Scope: "box", Service: "openai", Method: oauth.LoginDevice,
		UserCode: fakeUserCode, VerificationURI: "https://auth.example.test/device", ExpiresAt: exp, AccountEmail: "me@example.com"})
	if l.Method != api.SecretLoginMethodDevice || l.Scope != "box" || l.Service != "openai" || l.UserCode == nil || *l.UserCode != fakeUserCode ||
		l.VerificationUri == nil || l.AuthorizeUrl != nil || l.RedirectUri != nil || l.ExpiresAt == nil || !l.ExpiresAt.Equal(exp) ||
		l.AccountEmail == nil || *l.AccountEmail != "me@example.com" {
		t.Errorf("login %+v", l)
	}
	o := apiSecretOAuth(oauth.Token{Provider: "openai", AccessToken: "x", Origin: oauth.OriginSandbox, NeedsLogin: true, ExpiresAt: exp})
	if o.Provider != "openai" || o.Origin != api.SecretOAuthOriginSandbox || !o.NeedsLogin || o.ExpiresAt == nil || o.RefreshedAt != nil || o.AccountEmail != nil {
		t.Errorf("oauth %+v", o)
	}
	o = apiSecretOAuth(oauth.Token{Provider: "anthropic", AccessToken: "x", RefreshedAt: exp, Account: oauth.Account{Email: "me@example.com"}})
	if o.Origin != api.SecretOAuthOriginHost || o.NeedsLogin || o.ExpiresAt != nil || o.RefreshedAt == nil || o.AccountEmail == nil {
		t.Errorf("oauth %+v", o)
	}

	h := newLoginHarness(t)
	// Secret.oauth: an OAuth record shows its data and no token; an API
	// key has no oauth field.
	tok := oauth.Token{Provider: "anthropic", AccessToken: "sk-ant-oat01-LOGIN-ACCESS-SECRET", RefreshToken: "sk-ant-ort01-LOGIN-REFRESH-SECRET",
		ExpiresAt: exp, Origin: oauth.OriginHost, Account: oauth.Account{Email: "me@example.com"}}
	rec, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.sec.Set("global", "anthropic", rec); err != nil {
		t.Fatal(err)
	}
	if err := h.sec.Set("global", "openai", []byte("sk-openai-API-KEY-SECRET")); err != nil {
		t.Fatal(err)
	}
	var list []api.Secret
	h.expect(http.StatusOK, http.MethodGet, "/v1/secrets", nil, &list)
	found := 0
	for _, s := range list {
		switch s.Name {
		case "anthropic":
			found++
			if s.Oauth == nil || s.Oauth.Provider != "anthropic" || s.Oauth.Origin != api.SecretOAuthOriginHost ||
				s.Oauth.AccountEmail == nil || *s.Oauth.AccountEmail != "me@example.com" || s.Kind != secretKindService {
				t.Errorf("secret %+v, oauth %+v", s, s.Oauth)
			}
		case "openai":
			found++
			if s.Oauth != nil {
				t.Errorf("an API key has oauth %+v", s.Oauth)
			}
		}
	}
	if found != 2 {
		t.Errorf("list %+v", list)
	}

	// Service.login_methods.
	methods := func() map[string][]api.SecretLoginMethod {
		var svcs []api.Service
		h.expect(http.StatusOK, http.MethodGet, "/v1/services", nil, &svcs)
		out := map[string][]api.SecretLoginMethod{}
		for _, s := range svcs {
			if s.LoginMethods != nil {
				out[s.Name] = *s.LoginMethods
			}
		}
		return out
	}
	got := methods()
	if !slices.Equal(got["anthropic"], []api.SecretLoginMethod{api.SecretLoginMethodBrowser, api.SecretLoginMethodManual}) ||
		!slices.Equal(got["openai"], []api.SecretLoginMethod{api.SecretLoginMethodBrowser, api.SecretLoginMethodDevice}) ||
		!slices.Equal(got["google"], []api.SecretLoginMethod{api.SecretLoginMethodBrowser, api.SecretLoginMethodManual}) || len(got) != 3 {
		t.Errorf("login methods %v", got)
	}

	// DELETE of an OAuth service goes through the OAuth manager; another
	// secret does not.
	h.expect(http.StatusNoContent, http.MethodDelete, "/v1/secrets/global/anthropic", nil, nil)
	h.expect(http.StatusNoContent, http.MethodDelete, "/v1/secrets/global/openai", nil, nil)
	h.expectError(http.StatusNotFound, "not_found", http.MethodDelete, "/v1/secrets/global/openai", nil)
	if err := h.sec.Set("global", "github", []byte("ghp-SECRET")); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusNoContent, http.MethodDelete, "/v1/secrets/global/github", nil, nil)
	h.logins.mu.Lock()
	removes := slices.Clone(h.logins.removes)
	h.logins.mu.Unlock()
	if !slices.Equal(removes, []string{"global/anthropic", "global/openai", "global/openai"}) {
		t.Errorf("removes %q", removes)
	}
	if _, err := h.sec.Get("global", "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the record is still there: %v", err)
	}
	h.logins.mu.Lock()
	h.logins.removeErr = errors.New("the store is locked")
	h.logins.mu.Unlock()
	if err := h.sec.Set("global", "openai", []byte("sk-x")); err != nil {
		t.Fatal(err)
	}
	h.expectError(http.StatusInternalServerError, "internal", http.MethodDelete, "/v1/secrets/global/openai", nil)

	// With no OAuth manager, the services list no login methods.
	h.srv.logins = nil
	if got := methods(); len(got) != 0 {
		t.Errorf("login methods with no OAuth manager %v", got)
	}
	checkNoSecret(t, "the answers", string(h.allBodies()), "LOGIN-ACCESS-SECRET", "LOGIN-REFRESH-SECRET", "API-KEY-SECRET")
}

// The secrets of the logins with the real managers.
const (
	realAccess  = "sk-ant-oat01-REAL-LOGIN-ACCESS-0001"
	realRefresh = "sk-ant-ort01-REAL-LOGIN-REFRESH-0002"
	realCode    = "REALCODE0001XYZ"
)

// newTokenServer returns a fake token endpoint of the anthropic provider.
// It takes only the code realCode with a PKCE verifier.
func newTokenServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, oauth.MaxTokenRequest))
		req, err := oauth.ParseTokenRequest(r.Header.Get("Content-Type"), body)
		w.Header().Set("Content-Type", oauth.ContentTypeJSON)
		if err != nil || r.URL.Path != "/v1/oauth/token" || req.GrantType != oauth.GrantAuthorizationCode || req.Code != realCode || req.CodeVerifier == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(oauth.RenderTokenError("invalid_grant", "bad code"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  realAccess,
			"refresh_token": realRefresh,
			"token_type":    "Bearer",
			"expires_in":    3600,
			"account":       map[string]any{"uuid": "acc-1", "email_address": "real@example.com"},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newRealLoginEnv is newRealEnv with a real OAuth manager. Its anthropic
// provider sends the code exchange to a fake token endpoint. The sandbox
// manager uses the OAuth manager too, so that a remove cancels the logins
// of the scope of the sandbox.
func newRealLoginEnv(t *testing.T) (*realEnv, *syncBuffer) {
	t.Helper()
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	lay := pipeLayout(t)
	tokens := newTokenServer(t)
	env := &realEnv{drv: newPipeDriver()}
	ologs := &syncBuffer{}
	h := newHarness(t, func(o *Options) {
		st, err := oauth.OpenState("")
		if err != nil {
			t.Fatal(err)
		}
		p, ok := oauth.LookupProvider(oauth.ProviderAnthropic)
		if !ok {
			t.Fatal("no anthropic provider")
		}
		p.AuthorizeURLs = []string{"https://auth.example.test/oauth/authorize"}
		p.TokenURLs = []string{tokens.URL + "/v1/oauth/token"}
		p.ManualRedirectURL = "https://auth.example.test/oauth/code/callback"
		om, err := oauth.NewManager(oauth.Options{
			Store:     o.Secrets,
			State:     st,
			Providers: oauth.ProviderList{p},
			Bus:       o.Bus,
			Logger:    slog.New(slog.NewJSONHandler(ologs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		})
		if err != nil {
			t.Fatal(err)
		}
		tpl, err := templates.Open(o.Paths.TemplatesDir(), env.drv)
		if err != nil {
			t.Fatal(err)
		}
		live := o.Settings
		m, err := sandbox.NewManager(context.Background(), sandbox.Options{
			Paths: o.Paths,
			Settings: func() config.Settings {
				s := live.Get()
				s.Agents = map[string]config.Agent{"claude": {Template: "oci-layout:" + lay + ":claude"}}
				s.Resources = config.Resources{CPUs: 1, Memory: 512 << 20, Disk: 1 << 30}
				return s
			},
			Drivers:   map[string]backend.Driver{"gvisor": env.drv},
			Templates: tpl,
			Policy:    o.Policy,
			Secrets:   o.Secrets,
			Bus:       o.Bus,
			CACertPEM: []byte("-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n"),
			OAuth:     om,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { m.Close() })
		env.mgr = m
		o.Manager = m
		o.OAuth = om
		o.Drivers = map[string]backend.Driver{"gvisor": env.drv}
	})
	env.harness = h
	return env, ologs
}

// endOf waits until an operation ends and returns it.
func (e *realEnv) endOf(id string) api.Operation {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var o api.Operation
		e.expect(http.StatusOK, http.MethodGet, "/v1/operations/"+id, nil, &o)
		if o.State == api.OperationStateSucceeded || o.State == api.OperationStateFailed {
			return o
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("operation %s did not end", id)
	return api.Operation{}
}

// stateOf returns the state value of the authorize URL of a login.
func stateOf(t *testing.T, op api.Operation) string {
	t.Helper()
	if op.Login == nil || op.Login.AuthorizeUrl == nil {
		t.Fatalf("operation %+v has no authorize URL", op)
	}
	u, err := url.Parse(*op.Login.AuthorizeUrl)
	if err != nil {
		t.Fatal(err)
	}
	st := u.Query().Get("state")
	if st == "" {
		t.Fatalf("the authorize URL %s has no state value", u.Redacted())
	}
	return st
}

// TestHostLoginRealManagers runs manual logins on the host with the real
// sandbox manager and the real OAuth manager.
func TestHostLoginRealManagers(t *testing.T) {
	e, ologs := newRealLoginEnv(t)
	start := func(scope string) api.Operation {
		t.Helper()
		var op api.Operation
		e.expect(http.StatusAccepted, http.MethodPost, "/v1/secrets/"+scope+"/anthropic/login", map[string]string{"method": "manual"}, &op)
		if op.Kind != api.OperationKindSecretLogin || op.State != api.OperationStateRunning || op.Login == nil || op.Login.Method != api.SecretLoginMethodManual {
			t.Fatalf("operation %+v", op)
		}
		return op
	}

	// A cancel while the login waits for a code.
	op := start("global")
	st := stateOf(t, op)
	// A code of another login and a code with no state value give 400,
	// and the login still waits.
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": realCode + "#other-state"})
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": realCode})
	e.expect(http.StatusAccepted, http.MethodDelete, "/v1/operations/"+op.Id, nil, nil)
	end := e.endOf(op.Id)
	if end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "conflict" || end.Error.Message != "the operation was cancelled" {
		t.Fatalf("end %+v, error %+v", end, end.Error)
	}
	e.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": realCode + "#" + st})
	if _, err := e.sec.Get("global", "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("a cancelled login saved a record: %v", err)
	}

	// A login that completes.
	op = start("global")
	st = stateOf(t, op)
	e.expect(http.StatusOK, http.MethodPost, "/v1/operations/"+op.Id+"/code", map[string]string{"code": realCode + "#" + st}, nil)
	end = e.waitOp(op)
	if end.Login == nil || end.Login.AccountEmail == nil || *end.Login.AccountEmail != "real@example.com" {
		t.Fatalf("end login %+v", end.Login)
	}
	var list []api.Secret
	e.expect(http.StatusOK, http.MethodGet, "/v1/secrets", nil, &list)
	if len(list) != 1 || list[0].Name != "anthropic" || list[0].Oauth == nil || list[0].Oauth.Origin != api.SecretOAuthOriginHost ||
		list[0].Oauth.Provider != "anthropic" || list[0].Oauth.ExpiresAt == nil {
		t.Fatalf("secrets %+v", list)
	}

	// A remove of the sandbox of the scope cancels the login.
	var cop api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude"}, &cop)
	cop = e.waitOp(cop)
	name := cop.Sandbox.Name
	op = start(name)
	if op.Login.Scope != name {
		t.Errorf("login scope %q, want %q", op.Login.Scope, name)
	}
	var rop api.Operation
	e.expect(http.StatusAccepted, http.MethodDelete, "/v1/sandboxes/"+name+"?force=true", nil, &rop)
	e.waitOp(rop)
	end = e.endOf(op.Id)
	if end.State != api.OperationStateFailed || end.Error == nil || end.Error.Code != "conflict" {
		t.Errorf("end %+v, error %+v", end, end.Error)
	}
	if _, err := e.sec.Get(name, "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the removed sandbox has a record: %v", err)
	}

	// secret rm removes the record.
	e.expect(http.StatusNoContent, http.MethodDelete, "/v1/secrets/global/anthropic", nil, nil)
	if _, err := e.sec.Get("global", "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the record is still there: %v", err)
	}

	// No log line has a token or a code; no answer has a token.
	for what, s := range map[string]string{"the API log": e.logs.String(), "the OAuth log": ologs.String()} {
		for _, x := range []string{realAccess, realRefresh, realCode, st} {
			if strings.Contains(s, x) {
				t.Errorf("%s has the secret %q", what, x)
			}
		}
	}
	bodies := string(e.allBodies())
	for _, x := range []string{realAccess, realRefresh, realCode} {
		if strings.Contains(bodies, x) {
			t.Errorf("an answer has the secret %q", x)
		}
	}
}

// TestSecretLoginSDK runs the login calls of the SDK against the daemon
// and against the fake daemon of clienttest. Both answer in the same way.
func TestSecretLoginSDK(t *testing.T) {
	h := newLoginHarness(t)
	fake := clienttest.New(t)
	fc, err := client.New(fake.Host(), client.WithPollInterval(5*time.Millisecond, 20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, tc := range []struct {
		c     *client.Client
		state func(id string) string
	}{
		{serveLocal(t, h.harness), func(string) string { return fakeState }},
		{fc, clienttest.LoginState},
	} {
		c := tc.c
		check := func(call string, err error, status int, code string) {
			t.Helper()
			var e *client.Error
			if !errors.As(err, &e) || e.Status != status || e.Code != code {
				t.Errorf("client %d, %s: error %#v, want %d and %s", i, call, err, status, code)
			}
			if err != nil && strings.Contains(err.Error(), "AUTH-CODE-SECRET") {
				t.Errorf("client %d, %s: the error has the code: %v", i, call, err)
			}
		}

		// A manual login.
		op, err := c.StartSecretLogin(ctx, "global", "anthropic", api.SecretLoginRequest{Method: api.SecretLoginMethodManual})
		if err != nil {
			t.Fatalf("client %d: %v", i, err)
		}
		if op.Kind != api.OperationKindSecretLogin || op.State != api.OperationStateRunning || op.Login == nil ||
			op.Login.Method != api.SecretLoginMethodManual || op.Login.AuthorizeUrl == nil || !strings.Contains(*op.Login.AuthorizeUrl, "state="+tc.state(op.Id)) {
			t.Fatalf("client %d: operation %+v", i, op)
		}
		_, err = c.SubmitOperationCode(ctx, op.Id, "AUTH-CODE-SECRET-no-state")
		check("SubmitOperationCode with no state", err, http.StatusBadRequest, client.CodeInvalid)
		_, err = c.SubmitOperationCode(ctx, op.Id, "")
		check("SubmitOperationCode with no code", err, http.StatusBadRequest, client.CodeInvalid)
		if _, err := c.SubmitOperationCode(ctx, op.Id, "AUTH-CODE-SECRET#"+tc.state(op.Id)); err != nil {
			t.Fatalf("client %d: SubmitOperationCode: %v", i, err)
		}
		end, err := c.Wait(ctx, op.Id)
		if err != nil || end.Login == nil || end.Login.AccountEmail == nil || *end.Login.AccountEmail != "user@example.com" {
			t.Fatalf("client %d: Wait = %+v, %v", i, end, err)
		}
		_, err = c.SubmitOperationCode(ctx, op.Id, "AUTH-CODE-SECRET#"+tc.state(op.Id))
		check("SubmitOperationCode after the end", err, http.StatusConflict, client.CodeConflict)
		_, err = c.CancelOperation(ctx, op.Id)
		check("CancelOperation after the end", err, http.StatusConflict, client.CodeConflict)

		// A device login that is cancelled. The same Idempotency-Key gives
		// the same operation, and the key with another request gives 409.
		kctx := client.WithIdempotencyKey(ctx, "device-login")
		op, err = c.StartSecretLogin(kctx, "global", "openai", api.SecretLoginRequest{Method: api.SecretLoginMethodDevice})
		if err != nil {
			t.Fatalf("client %d: %v", i, err)
		}
		if again, err := c.StartSecretLogin(kctx, "global", "openai", api.SecretLoginRequest{Method: api.SecretLoginMethodDevice}); err != nil || again.Id != op.Id {
			t.Errorf("client %d: the repeated start = %+v, %v; want operation %s", i, again, err, op.Id)
		}
		_, err = c.StartSecretLogin(kctx, "global", "openai", api.SecretLoginRequest{Method: api.SecretLoginMethodBrowser})
		check("StartSecretLogin with the key of another request", err, http.StatusConflict, client.CodeConflict)
		if op.Login == nil || op.Login.UserCode == nil || op.Login.VerificationUri == nil {
			t.Fatalf("client %d: operation %+v", i, op)
		}
		_, err = c.SubmitOperationCode(ctx, op.Id, "AUTH-CODE-SECRET#x")
		check("SubmitOperationCode of a device login", err, http.StatusConflict, client.CodeConflict)
		if _, err := c.CancelOperation(ctx, op.Id); err != nil {
			t.Fatalf("client %d: CancelOperation: %v", i, err)
		}
		end, err = c.Wait(ctx, op.Id)
		check("Wait after a cancel", err, http.StatusConflict, client.CodeConflict)
		if end == nil || end.State != api.OperationStateFailed || end.Error == nil || end.Error.Message != "the operation was cancelled" {
			t.Errorf("client %d: the cancelled operation %+v", i, end)
		}

		// The errors of the start and of the other calls.
		_, err = c.StartSecretLogin(ctx, "global", "github", api.SecretLoginRequest{Method: api.SecretLoginMethodBrowser})
		check("StartSecretLogin of github", err, http.StatusBadRequest, client.CodeInvalid)
		_, err = c.StartSecretLogin(ctx, "global", "anthropic", api.SecretLoginRequest{Method: api.SecretLoginMethodDevice})
		check("StartSecretLogin with a method of another provider", err, http.StatusBadRequest, client.CodeInvalid)
		_, err = c.StartSecretLogin(ctx, "nosuch", "anthropic", api.SecretLoginRequest{Method: api.SecretLoginMethodBrowser})
		check("StartSecretLogin in an unknown scope", err, http.StatusNotFound, client.CodeNotFound)
		_, err = c.SubmitOperationCode(ctx, "op-nosuch", "AUTH-CODE-SECRET#x")
		check("SubmitOperationCode of an unknown operation", err, http.StatusNotFound, client.CodeNotFound)
		_, err = c.CancelOperation(ctx, "op-nosuch")
		check("CancelOperation of an unknown operation", err, http.StatusNotFound, client.CodeNotFound)
	}

	// The fake keeps the secret entry of the login, with no token.
	var list []api.Secret
	fake.Lock()
	for _, s := range fake.Secrets {
		list = append(list, s)
	}
	fake.Unlock()
	if len(list) != 1 || list[0].Name != "anthropic" || list[0].Oauth == nil || list[0].Oauth.Origin != api.SecretOAuthOriginHost {
		t.Errorf("the fake secrets %+v", list)
	}
	checkNoSecret(t, "the log", h.logs.String())
}
