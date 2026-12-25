package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// mgrState is the state value of the login URLs of the manager tests
// (see loginURL). No log line may show it.
const mgrState = "state-value-0123456789"

// fakeApprover is a BrowserApprover that gives one answer and records the
// requests. With gate set, it waits for gate or for the end of ctx.
type fakeApprover struct {
	mu    sync.Mutex
	reqs  []approvals.Request
	ok    bool
	scope string
	err   error
	gate  chan struct{}
}

func (f *fakeApprover) AskBrowser(ctx context.Context, req approvals.Request) (bool, string, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	ok, scope, err, gate := f.ok, f.scope, f.err, f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return false, "", ctx.Err()
		}
	}
	return ok, scope, err
}

func (f *fakeApprover) requests() []approvals.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]approvals.Request(nil), f.reqs...)
}

func (f *fakeApprover) set(ok bool, scope string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ok, f.scope, f.err = ok, scope, err
}

// fakeOpener records the URLs that the manager opens.
type fakeOpener struct {
	mu   sync.Mutex
	urls []string
	err  error
}

func (f *fakeOpener) open(_ context.Context, u *url.URL) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.urls = append(f.urls, u.String())
	return f.err
}

func (f *fakeOpener) opened() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.urls...)
}

func (f *fakeOpener) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// redirectCall is a call of fakeForwarder.OpenRedirect.
type redirectCall struct {
	sandbox string
	port    uint16
	v6      bool
}

// fakeForwarder is a Redirector that counts the open forwards of each
// port. A count below zero tells that a forward closed twice. With gate
// set, OpenRedirect waits for gate or for the end of ctx; entered then
// gets a value for each call.
type fakeForwarder struct {
	mu      sync.Mutex
	calls   []redirectCall
	open    map[uint16]int
	err     error
	gate    chan struct{}
	entered chan struct{}
}

func newFakeForwarder() *fakeForwarder { return &fakeForwarder{open: map[uint16]int{}} }

func (f *fakeForwarder) OpenRedirect(ctx context.Context, sandbox string, port uint16, v6 bool) (func(), error) {
	f.mu.Lock()
	f.calls = append(f.calls, redirectCall{sandbox, port, v6})
	err, gate, entered := f.err, f.gate, f.entered
	f.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.open[port]++
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		f.open[port]--
		f.mu.Unlock()
	}, nil
}

func (f *fakeForwarder) count(port uint16) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open[port]
}

func (f *fakeForwarder) callList() []redirectCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]redirectCall(nil), f.calls...)
}

func (f *fakeForwarder) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// managerFixture is a Manager with a memory store, a memory state, an
// event bus, a log buffer and fakes for the policy, the approvals, the
// opener, the redirector and the agent files.
type managerFixture struct {
	m         *Manager
	store     secrets.Store
	state     *State
	bus       *events.Bus
	evs       <-chan events.Event
	logs      *logBuffer
	policy    *fakePolicy
	appr      *fakeApprover
	opener    *fakeOpener
	redir     *fakeForwarder
	approvals atomic.Bool
	pushes    chan string
	pushErr   atomic.Pointer[error]
}

func newManagerFixture(t *testing.T, edit func(o *Options)) *managerFixture {
	t.Helper()
	fx := &managerFixture{
		store:  secrets.NewMemory(),
		bus:    events.NewBus(1024),
		logs:   &logBuffer{},
		policy: &fakePolicy{d: allowAll},
		appr:   &fakeApprover{ok: true, scope: approvals.ScopeOnce},
		opener: &fakeOpener{},
		redir:  newFakeForwarder(),
		pushes: make(chan string, 16),
	}
	fx.approvals.Store(true)
	var stop func()
	fx.evs, stop = fx.bus.Subscribe(events.Filter{})
	t.Cleanup(stop)
	var err error
	fx.state, err = OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	o := Options{
		Store:     fx.store,
		State:     fx.state,
		Bus:       fx.bus,
		Policy:    fx.policy,
		Approvals: fx.appr,
		Settings: func() config.Settings {
			s := config.Defaults()
			s.Approvals.Enabled = fx.approvals.Load()
			return s
		},
		Opener:     fx.opener.open,
		Redirector: fx.redir,
		AgentFiles: func(_ context.Context, sandbox string) error {
			fx.pushes <- sandbox
			if p := fx.pushErr.Load(); p != nil {
				return *p
			}
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(fx.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if edit != nil {
		edit(&o)
	}
	fx.m, err = NewManager(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fx.m.SandboxStopped("box") })
	return fx
}

// browserEvents returns the oauth.browser events that the bus has sent
// so far.
func (fx *managerFixture) browserEvents(t *testing.T) []events.OAuthBrowser {
	t.Helper()
	var out []events.OAuthBrowser
	for _, e := range waittest.Drain(fx.evs, 50*time.Millisecond) {
		b, _ := json.Marshal(e)
		if d, ok := e.Data.(events.OAuthBrowser); ok {
			if d.URL == "" {
				checkClean(t, "an event", string(b), mgrState)
			}
			out = append(out, d)
		} else {
			checkClean(t, "an event", string(b), mgrState)
		}
	}
	return out
}

// checkLog fails when the log shows the state value or the code challenge
// of a login URL, or a query.
func (fx *managerFixture) checkLog(t *testing.T) {
	t.Helper()
	checkClean(t, "the log", fx.logs.String(), mgrState, testChallenge, "client_id=", "code=1")
}

// waitFor waits until cond is true, or fails after 30 seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func anthropicLogin(t *testing.T, redirect string) BrowserRequest {
	t.Helper()
	return BrowserRequest{
		Sandbox:  "box",
		Services: []string{"github", "anthropic"},
		URL:      loginURL(t, mustProvider(t, ProviderAnthropic), redirect),
		Process:  approvals.ProcessInfo{PID: 42, Command: "claude", User: "dev"},
	}
}

func TestNewManagerNeedsParts(t *testing.T) {
	st, err := OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewManager(Options{State: st}); err == nil {
		t.Error("NewManager with no store gave no error")
	}
	if _, err := NewManager(Options{Store: secrets.NewMemory()}); err == nil {
		t.Error("NewManager with no state gave no error")
	}
	bad := ProviderList{mustProvider(t, ProviderAnthropic), mustProvider(t, ProviderAnthropic)}
	if _, err := NewManager(Options{Store: secrets.NewMemory(), State: st, Providers: bad}); err == nil {
		t.Error("NewManager with two providers of the same name gave no error")
	}
	m, err := NewManager(Options{Store: secrets.NewMemory(), State: st})
	if err != nil {
		t.Fatal(err)
	}
	if m.Proxy() == nil || m.Refresher() == nil || m.State() != st {
		t.Error("the accessors give nil")
	}
	// With no policy, no URL opens.
	r := m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback"))
	if r.Opened || r.Message != reasonNoPolicy+msgHostLogin+"sandpit secret login anthropic" {
		t.Errorf("result %+v", r)
	}
}

// A login URL of a bound service opens with no approval, after its
// redirect forward opens. The event and the log have no query.
func TestManagerLoginOpens(t *testing.T) {
	fx := newManagerFixture(t, nil)
	req := anthropicLogin(t, "http://localhost:45678/callback")
	r := fx.m.HandleBrowser(context.Background(), req)
	if !r.Opened || r.Message != msgOpenedLogin {
		t.Fatalf("result %+v", r)
	}
	if got := fx.opener.opened(); len(got) != 1 || !strings.Contains(got[0], "state="+mgrState) {
		t.Errorf("opened %q, want the canonical login URL", got)
	}
	if calls := fx.redir.callList(); len(calls) != 1 || calls[0] != (redirectCall{"box", 45678, true}) {
		t.Errorf("redirect calls %+v", calls)
	}
	if fx.redir.count(45678) != 1 {
		t.Errorf("open forwards %d, want 1", fx.redir.count(45678))
	}
	if ports := fx.m.guestLoginPorts("box"); len(ports) != 1 || ports[45678] {
		t.Errorf("logins %v", ports)
	}
	if n := len(fx.appr.requests()); n != 0 {
		t.Errorf("%d approvals for a login URL, want 0", n)
	}
	evs := fx.browserEvents(t)
	if len(evs) != 1 {
		t.Fatalf("events %+v", evs)
	}
	ev := evs[0]
	if ev.Decision != events.OAuthBrowserOpened || !ev.Login || ev.RedirectPort != 45678 || ev.URL != "" ||
		ev.Host != "claude.com" || ev.Sandbox != "box" {
		t.Errorf("event %+v", ev)
	}
	fx.checkLog(t)
	if !strings.Contains(fx.logs.String(), "opened the redirect forward") {
		t.Errorf("the log has no line for the forward: %s", fx.logs.String())
	}

	// A redirect to 127.0.0.1 needs no forward on [::1].
	r = fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://127.0.0.1:45679/callback"))
	if !r.Opened {
		t.Fatalf("result %+v", r)
	}
	if calls := fx.redir.callList(); len(calls) != 2 || calls[1] != (redirectCall{"box", 45679, false}) {
		t.Errorf("redirect calls %+v", calls)
	}
}

// A login URL with a scope that Sandpit does not know opens. The log names
// the scope.
func TestManagerUnknownScope(t *testing.T) {
	fx := newManagerFixture(t, nil)
	req := anthropicLogin(t, "http://localhost:45678/callback")
	if r := fx.m.HandleBrowser(context.Background(), req); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	if strings.Contains(fx.logs.String(), "scopes that Sandpit does not know") {
		t.Errorf("the log has a line for known scopes: %s", fx.logs.String())
	}
	req.URL = withQuery(t, req.URL, func(q url.Values) { q.Set("scope", q.Get("scope")+" org:desktop_config org:new_scope") })
	if r := fx.m.HandleBrowser(context.Background(), req); !r.Opened {
		t.Fatalf("result with a new scope %+v", r)
	}
	if got := fx.logs.String(); !strings.Contains(got, "scopes that Sandpit does not know") || !strings.Contains(got, "scopes=org:new_scope") {
		t.Errorf("the log does not name the new scope only: %s", got)
	}
	fx.checkLog(t)
}

// When Sandpit does not open a login page, the message to the guest has
// the command for a login on the host.
func TestManagerHostLoginHint(t *testing.T) {
	const global = "Command for the host: sandpit secret login anthropic"
	deny := func(o *Options) { o.Policy = &fakePolicy{d: denyAll} }
	fx := newManagerFixture(t, deny)
	req := anthropicLogin(t, "http://localhost:45678/callback")
	r := fx.m.HandleBrowser(context.Background(), req)
	if r.Opened || !strings.Contains(r.Message, "Rule r-deny denies") || !strings.HasSuffix(r.Message, global) {
		t.Errorf("policy deny: %+v", r)
	}
	// A global login has no effect when the sandbox has its own secret.
	putManagerRecord(t, fx.store, "box", time.Now().Add(time.Hour), "me@example.com")
	r = fx.m.HandleBrowser(context.Background(), req)
	if !strings.HasSuffix(r.Message, global+" --sandbox box") {
		t.Errorf("own secret: %+v", r)
	}
	// Another URL gets no command, and a flood gets none.
	r = fx.m.HandleBrowser(context.Background(), BrowserRequest{Sandbox: "box", Services: []string{"anthropic"}, URL: "https://claude.com/pricing"})
	if strings.Contains(r.Message, "secret login") {
		t.Errorf("another URL: %+v", r)
	}
	for range BrowserRateLimit {
		r = fx.m.HandleBrowser(context.Background(), req)
	}
	if r.Message != reasonRateLimit {
		t.Errorf("flood: %+v", r)
	}

	fx = newManagerFixture(t, nil)
	fx.redir.fail(errors.New("in use"))
	r = fx.m.HandleBrowser(context.Background(), req)
	if !strings.Contains(r.Message, "cannot forward it now. Log in on the host instead, ") || !strings.HasSuffix(r.Message, global) {
		t.Errorf("redirect fails: %+v", r)
	}

	// The user denies a login page with a new parameter.
	fx = newManagerFixture(t, nil)
	fx.appr.set(false, "", nil)
	r = fx.m.HandleBrowser(context.Background(), BrowserRequest{Sandbox: "box", Services: req.Services, URL: req.URL + "&new=1"})
	if r.Opened || !strings.HasPrefix(r.Message, msgUserDenied+" ") || !strings.HasSuffix(r.Message, global) {
		t.Errorf("user deny: %+v", r)
	}
}

// When the opener fails, the result is "not opened", the event has the
// full login URL, and the forward stays open. The log has no query.
func TestManagerOpenerFails(t *testing.T) {
	fx := newManagerFixture(t, nil)
	fx.opener.fail(errors.New("no program can open a URL on this host"))
	req := anthropicLogin(t, "http://localhost:45678/callback")
	r := fx.m.HandleBrowser(context.Background(), req)
	if r.Opened || r.Message != msgNotOpened {
		t.Fatalf("result %+v", r)
	}
	if strings.Contains(r.Message, mgrState) {
		t.Errorf("the message %q has the state value", r.Message)
	}
	evs := fx.browserEvents(t)
	if len(evs) != 1 || evs[0].Decision != events.OAuthBrowserNotOpened || !strings.Contains(evs[0].URL, "state="+mgrState) {
		t.Fatalf("events %+v", evs)
	}
	if fx.redir.count(45678) != 1 {
		t.Error("the forward closed after the opener failed")
	}
	fx.checkLog(t)

	// A URL that is not a login URL gets no URL in its event.
	fx.appr.set(true, approvals.ScopeOnce, nil)
	r = fx.m.HandleBrowser(context.Background(), BrowserRequest{Sandbox: "box", URL: "https://github.com/login/device?code=1"})
	if r.Opened || r.Message != msgNotOpened {
		t.Fatalf("result %+v", r)
	}
	for _, ev := range fx.browserEvents(t) {
		if ev.URL != "" {
			t.Errorf("event %+v has the URL of a URL that is not a login URL", ev)
		}
	}
}

// When the redirect forward cannot open, for example because the host
// port is in use, the login URL does not open.
func TestManagerRedirectFails(t *testing.T) {
	fx := newManagerFixture(t, nil)
	fx.redir.fail(errors.New("the host address 127.0.0.1:45678 is in use by a published port of sandbox other-box"))
	r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback"))
	if r.Opened || !strings.HasPrefix(r.Message, msgRedirect) || !strings.Contains(r.Message, "port 45678 is in use") {
		t.Fatalf("result %+v", r)
	}
	if strings.Contains(r.Message, "other-box") {
		t.Errorf("the guest message %q names another sandbox", r.Message)
	}
	if got := fx.opener.opened(); len(got) != 0 {
		t.Errorf("opened %q after the forward failed", got)
	}
	if ports := fx.m.guestLoginPorts("box"); len(ports) != 0 {
		t.Errorf("logins %v after the forward failed", ports)
	}
	evs := fx.browserEvents(t)
	if len(evs) != 1 || evs[0].Decision != events.OAuthBrowserDenied || evs[0].URL != "" || !strings.Contains(evs[0].Reason, "other-box") {
		t.Errorf("events %+v", evs)
	}
	// The next try opens a forward again.
	fx.redir.fail(nil)
	if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback")); !r.Opened {
		t.Errorf("result %+v", r)
	}

	// With no redirector, no login URL with a loopback redirect opens.
	fx2 := newManagerFixture(t, func(o *Options) { o.Redirector = nil })
	r = fx2.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback"))
	if r.Opened || !strings.Contains(r.Message, ErrNoRedirector.Error()) {
		t.Errorf("result %+v", r)
	}
	if got := fx2.opener.opened(); len(got) != 0 {
		t.Errorf("opened %q with no redirector", got)
	}
}

// A URL that is not a login URL opens only after an approval.
func TestManagerAsk(t *testing.T) {
	fx := newManagerFixture(t, nil)
	other := BrowserRequest{
		Sandbox: "box",
		URL:     "https://github.com/login/device?code=1",
		Process: approvals.ProcessInfo{PID: 7, Command: "gh", User: "dev"},
	}

	// Allow once.
	r := fx.m.HandleBrowser(context.Background(), other)
	if !r.Opened || r.Message != msgOpened {
		t.Fatalf("result %+v", r)
	}
	reqs := fx.appr.requests()
	if len(reqs) != 1 {
		t.Fatalf("approval requests %+v", reqs)
	}
	ar := reqs[0]
	if ar.Sandbox != "box" || ar.Browser == nil || ar.Browser.URL != "https://github.com/login/device?code=1" || ar.Browser.Login ||
		ar.Process == nil || *ar.Process != other.Process {
		t.Errorf("approval request %+v %+v", ar, ar.Browser)
	}
	evs := fx.browserEvents(t)
	if len(evs) != 2 || evs[0].Decision != events.OAuthBrowserAsked || evs[1].Decision != events.OAuthBrowserOpened {
		t.Errorf("events %+v", evs)
	}

	// Deny.
	fx.appr.set(false, approvals.ScopeOnce, nil)
	r = fx.m.HandleBrowser(context.Background(), other)
	if r.Opened || r.Message != msgUserDenied {
		t.Errorf("result %+v", r)
	}
	evs = fx.browserEvents(t)
	if len(evs) != 2 || evs[1].Decision != events.OAuthBrowserDenied || evs[1].Reason != msgUserDenied {
		t.Errorf("events %+v", evs)
	}

	// Too many approvals wait.
	fx.appr.set(false, "", approvals.ErrTooManyPending)
	if r := fx.m.HandleBrowser(context.Background(), other); r.Opened || r.Message != msgTooMany {
		t.Errorf("result %+v", r)
	}
	// Another error.
	fx.appr.set(false, "", errors.New("the approval store is closed"))
	if r := fx.m.HandleBrowser(context.Background(), other); r.Opened || r.Message != msgAskFailed {
		t.Errorf("result %+v", r)
	}

	// An allow for the sandbox allows the host until the stop.
	fx.limiterReset()
	fx.appr.set(true, approvals.ScopeSandbox, nil)
	if r := fx.m.HandleBrowser(context.Background(), other); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	n := len(fx.appr.requests())
	if r := fx.m.HandleBrowser(context.Background(), other); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	if len(fx.appr.requests()) != n {
		t.Error("a granted host asked again")
	}
	evs = fx.browserEvents(t)
	if last := evs[len(evs)-1]; last.Decision != events.OAuthBrowserOpened || last.Reason != reasonGranted {
		t.Errorf("event %+v", last)
	}
	fx.checkLog(t)
}

// limiterReset forgets the rate count of the sandbox "box".
func (fx *managerFixture) limiterReset() { fx.m.limiter.Forget("box") }

// With approvals off, a URL that is not a login URL does not open. A login
// URL that the policy asks about also needs an approval.
func TestManagerApprovalsOff(t *testing.T) {
	fx := newManagerFixture(t, nil)
	fx.approvals.Store(false)
	r := fx.m.HandleBrowser(context.Background(), BrowserRequest{Sandbox: "box", URL: "https://github.com/login/device?code=1"})
	if r.Opened || r.Message != reasonOff {
		t.Errorf("result %+v", r)
	}
	if n := len(fx.appr.requests()); n != 0 {
		t.Errorf("%d approvals with approvals off", n)
	}
	// A login URL still opens.
	if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback")); !r.Opened {
		t.Errorf("result %+v", r)
	}

	// The policy asks about the login URL: with approvals on, the user
	// decides, and the approval tells that it is a login.
	fx.approvals.Store(true)
	fx.policy.mu.Lock()
	fx.policy.d = askAll
	fx.policy.mu.Unlock()
	r = fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45679/callback"))
	if !r.Opened || r.Message != msgOpenedLogin {
		t.Fatalf("result %+v", r)
	}
	reqs := fx.appr.requests()
	if len(reqs) != 1 || !reqs[0].Browser.Login || !strings.Contains(reqs[0].Browser.URL, "state="+mgrState) {
		t.Errorf("approval requests %+v", reqs)
	}
	if fx.redir.count(45679) != 1 {
		t.Error("no forward after the approval")
	}

	// The policy denies.
	fx.policy.mu.Lock()
	fx.policy.d = denyAll
	fx.policy.mu.Unlock()
	r = fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45680/callback"))
	if r.Opened || !strings.HasPrefix(r.Message, reasonPolicyDeny) {
		t.Errorf("result %+v", r)
	}
	if fx.redir.count(45680) != 0 {
		t.Error("a forward for a denied URL")
	}
	fx.checkLog(t)
}

// A guest that sends too many URLs gets one rate-limit event in each
// window, not one for each URL.
func TestManagerRateLimitEvents(t *testing.T) {
	fx := newManagerFixture(t, nil)
	fx.approvals.Store(false)
	req := BrowserRequest{Sandbox: "box", URL: "https://github.com/login/device?code=1"}
	for range BrowserRateLimit + 20 {
		fx.m.HandleBrowser(context.Background(), req)
	}
	limited := 0
	evs := fx.browserEvents(t)
	for _, ev := range evs {
		if ev.Reason == reasonRateLimit {
			limited++
		}
	}
	if limited != 1 || len(evs) != BrowserRateLimit+1 {
		t.Errorf("%d events, %d for the rate limit; want %d and 1", len(evs), limited, BrowserRateLimit+1)
	}
	if r := fx.m.HandleBrowser(context.Background(), req); r.Message != reasonRateLimit {
		t.Errorf("result %+v", r)
	}
	// Another sandbox has its own record.
	req2 := req
	req2.Sandbox = "box2"
	for range BrowserRateLimit + 1 {
		fx.m.HandleBrowser(context.Background(), req2)
	}
	limited = 0
	for _, ev := range fx.browserEvents(t) {
		if ev.Reason == reasonRateLimit && ev.Sandbox == "box2" {
			limited++
		}
	}
	if limited != 1 {
		t.Errorf("%d rate-limit events of box2, want 1", limited)
	}
	// A stop forgets the count.
	fx.m.SandboxStopped("box")
	if r := fx.m.HandleBrowser(context.Background(), req); r.Message != reasonOff {
		t.Errorf("result after the stop %+v", r)
	}
}

// The record of the rate-limit events stays small.
func TestManagerQuietRecordLimit(t *testing.T) {
	fx := newManagerFixture(t, nil)
	for i := range maxQuietSandboxes + 10 {
		if !fx.m.loud("sb" + strconv.Itoa(i)) {
			t.Fatalf("entry %d is quiet", i)
		}
	}
	fx.m.quietMu.Lock()
	n := len(fx.m.quiet)
	fx.m.quietMu.Unlock()
	if n > maxQuietSandboxes {
		t.Errorf("%d entries, want at most %d", n, maxQuietSandboxes)
	}
}

// HandleBrowser refuses a request with a bad sandbox name, and a URL that
// is not valid gets a denied event with no query.
func TestManagerBadInput(t *testing.T) {
	fx := newManagerFixture(t, nil)
	for _, sb := range []string{"", secrets.ScopeGlobal, "Bad Name", strings.Repeat("a", 300)} {
		r := fx.m.HandleBrowser(context.Background(), BrowserRequest{Sandbox: sb, URL: "https://github.com/"})
		if r.Opened || r.Message != msgInvalidInput {
			t.Errorf("sandbox %q: %+v", sb, r)
		}
	}
	if evs := fx.browserEvents(t); len(evs) != 0 {
		t.Errorf("events %+v for bad sandbox names", evs)
	}
	r := fx.m.HandleBrowser(context.Background(), BrowserRequest{Sandbox: "box", URL: "javascript:alert(1)?state=" + mgrState})
	if r.Opened || strings.Contains(r.Message, mgrState) {
		t.Errorf("result %+v", r)
	}
	evs := fx.browserEvents(t)
	if len(evs) != 1 || evs[0].Decision != events.OAuthBrowserDenied {
		t.Errorf("events %+v", evs)
	}
	fx.checkLog(t)
}

// putManagerRecord stores an OAuth record of the provider anthropic in the
// scope.
func putManagerRecord(t *testing.T, store secrets.Store, scope string, expires time.Time, email string) {
	t.Helper()
	p := mustProvider(t, ProviderAnthropic)
	tok := Token{
		Provider:     p.Name,
		ClientID:     p.ClientID,
		AccessToken:  pxAccess,
		RefreshToken: pxRefresh,
		ExpiresAt:    expires.UTC(),
		Scopes:       []string{"user:inference"},
		Account:      Account{Email: email},
		Origin:       OriginHost,
	}
	b, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(scope, "anthropic", b); err != nil {
		t.Fatal(err)
	}
}

// GuestTokens makes the first placeholders of a sandbox once, and then
// gives the current ones with the data of the current record.
func TestManagerGuestTokens(t *testing.T) {
	fx := newManagerFixture(t, nil)
	if _, ok, err := fx.m.GuestTokens("box", "anthropic"); ok || err != nil {
		t.Errorf("no record: ok %v, error %v", ok, err)
	}
	if _, ok, err := fx.m.GuestTokens("box", "github"); ok || err != nil {
		t.Errorf("no provider: ok %v, error %v", ok, err)
	}
	if _, ok, err := fx.m.GuestTokens(secrets.ScopeGlobal, "anthropic"); ok || err != nil {
		t.Errorf("global scope: ok %v, error %v", ok, err)
	}
	if err := fx.store.Set(secrets.ScopeGlobal, "openai", []byte("sk-plain-api-key")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := fx.m.GuestTokens("box", "openai"); ok || err != nil {
		t.Errorf("an API key: ok %v, error %v", ok, err)
	}

	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	putManagerRecord(t, fx.store, secrets.ScopeGlobal, exp, "a@example.com")
	gt, ok, err := fx.m.GuestTokens("box", "anthropic")
	if err != nil || !ok {
		t.Fatalf("GuestTokens: ok %v, error %v", ok, err)
	}
	if !strings.Contains(gt.Access, PlaceholderMark) || gt.Access == pxAccess || gt.Refresh == "" || gt.Refresh == pxRefresh {
		t.Errorf("placeholders %q %q", gt.Access, gt.Refresh)
	}
	if !gt.ExpiresAt.Equal(exp) || gt.Account.Email != "a@example.com" {
		t.Errorf("tokens %+v", gt)
	}

	// A new record (a refresh on the host) keeps the placeholders.
	exp2 := exp.Add(time.Hour)
	putManagerRecord(t, fx.store, secrets.ScopeGlobal, exp2, "b@example.com")
	gt2, ok, err := fx.m.GuestTokens("box", "anthropic")
	if err != nil || !ok {
		t.Fatalf("GuestTokens: ok %v, error %v", ok, err)
	}
	if gt2.Access != gt.Access || gt2.Refresh != gt.Refresh {
		t.Error("GuestTokens made new placeholders for a sandbox that has some")
	}
	if !gt2.ExpiresAt.Equal(exp2) || gt2.Account.Email != "b@example.com" {
		t.Errorf("tokens %+v, want the data of the new record", gt2)
	}
	if n := len(fx.state.Known("box", "anthropic")); n != 2 {
		t.Errorf("%d known placeholders, want 2", n)
	}

	// The injector hooks see the same placeholders.
	h := fx.m.InjectorHooks()
	if cur, ok := h.Current("box", "anthropic"); !ok || cur.Access != gt.Access {
		t.Errorf("Current %+v", cur)
	}
	if kind, ok := h.Lookup("box", "anthropic", gt.Refresh); !ok || kind != TokenRefresh {
		t.Errorf("Lookup %v %v", kind, ok)
	}
	if got := h.Placeholders("box", "anthropic"); len(got) != 2 {
		t.Errorf("Placeholders %q", got)
	}
	if got := fx.m.Placeholders("box"); len(got) != 2 {
		t.Errorf("Placeholders of the sandbox %q", got)
	}
	tok, err := h.Fresh(context.Background(), secrets.ScopeGlobal, "anthropic", time.Minute)
	if err != nil || tok.AccessToken != pxAccess {
		t.Errorf("Fresh: %v", err)
	}

	// A record of the sandbox scope comes first.
	putManagerRecord(t, fx.store, "box3", exp, "c@example.com")
	gt3, ok, err := fx.m.GuestTokens("box3", "anthropic")
	if err != nil || !ok || gt3.Account.Email != "c@example.com" {
		t.Errorf("sandbox record: %+v %v %v", gt3, ok, err)
	}

	// A record of another provider is an error.
	p := mustProvider(t, ProviderOpenAI)
	bad := Token{Provider: p.Name, ClientID: p.ClientID, AccessToken: pxAccess, Origin: OriginHost}
	b, err := bad.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.store.Set("box4", "anthropic", b); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := fx.m.GuestTokens("box4", "anthropic"); ok || err == nil {
		t.Errorf("a record of another provider: ok %v, error %v", ok, err)
	}

	// Forget removes the placeholders of the sandbox.
	fx.m.Forget("box")
	if got := fx.m.Placeholders("box"); len(got) != 0 {
		t.Errorf("Placeholders after Forget %q", got)
	}
	checkClean(t, "the log", fx.logs.String())
}

// Two starts at the same time make one generation.
func TestManagerGuestTokensConcurrent(t *testing.T) {
	fx := newManagerFixture(t, nil)
	putManagerRecord(t, fx.store, secrets.ScopeGlobal, time.Now().Add(time.Hour), "a@example.com")
	var wg sync.WaitGroup
	access := make(chan string, 8)
	for range 8 {
		wg.Go(func() {
			gt, ok, err := fx.m.GuestTokens("box", "anthropic")
			if err != nil || !ok {
				t.Errorf("GuestTokens: %v %v", ok, err)
				return
			}
			access <- gt.Access
		})
	}
	wg.Wait()
	close(access)
	first := ""
	for a := range access {
		if first == "" {
			first = a
		}
		if a != first {
			t.Errorf("two placeholders %q and %q", first, a)
		}
	}
	if n := len(fx.state.Known("box", "anthropic")); n != 2 {
		t.Errorf("%d known placeholders, want 2 (one generation)", n)
	}
}

// The policy request of a URL comes from the canonical URL.
func TestManagerPolicyRequest(t *testing.T) {
	fx := newManagerFixture(t, nil)
	fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback"))
	reqs := fx.policy.requests()
	if len(reqs) != 1 || reqs[0].Host != "claude.com" || reqs[0].Port != 443 || reqs[0].Phase != policy.PhaseHTTP {
		t.Errorf("policy requests %+v", reqs)
	}
}
