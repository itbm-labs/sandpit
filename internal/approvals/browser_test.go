package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/policy"
)

const testBrowserURL = "https://github.com/login/device?code=ABCD-1234&state=s1"

func browserReq(sandbox, rawURL string, login bool) Request {
	return Request{
		Sandbox: sandbox,
		Process: &ProcessInfo{PID: 9, Command: "gh auth login", User: "agent"},
		Browser: &BrowserRequest{URL: rawURL, Login: login},
	}
}

func askBrowserAsync(m *Manager, ctx context.Context, req Request) <-chan signOutcome {
	ch := make(chan signOutcome, 1)
	go func() {
		a, sc, err := m.AskBrowser(ctx, req)
		ch <- signOutcome{a, sc, err}
	}()
	return ch
}

// The scopes of a browser answer: "once" and "sandbox" allow, "always" is
// not valid, and no answer adds a rule.
func TestBrowserScopes(t *testing.T) {
	tests := []struct {
		name    string
		answer  Answer
		wantErr string
		allow   bool
		scope   string
		state   string
	}{
		{"allow once", Answer{Decision: policy.Allow, Scope: ScopeOnce}, "", true, ScopeOnce, StateAllowed},
		{"allow default scope", Answer{Decision: policy.Allow}, "", true, ScopeOnce, StateAllowed},
		{"allow sandbox", Answer{Decision: policy.Allow, Scope: ScopeSandbox}, "", true, ScopeSandbox, StateAllowed},
		{"allow always", Answer{Decision: policy.Allow, Scope: ScopeAlways}, "a browser approval takes the scope once or sandbox, not always", false, "", ""},
		{"deny", Answer{Decision: policy.Deny}, "", false, ScopeOnce, StateDenied},
		{"deny sandbox", Answer{Decision: policy.Deny, Scope: ScopeSandbox}, "scope must be once", false, "", ""},
		{"deny always", Answer{Decision: policy.Deny, Scope: ScopeAlways}, "scope must be once", false, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules := &fakeRules{}
			bus := events.NewBus(0)
			evs, cancel := bus.Subscribe(events.Filter{})
			defer cancel()
			m := newTestManager(rules, bus, time.Minute)
			ch := askBrowserAsync(m, context.Background(), browserReq("box", testBrowserURL, false))
			p := waitPending(t, m, 1)[0]
			select {
			case ev := <-evs:
				pd, ok := ev.Data.(Pending)
				if ev.Type != events.TypeApprovalRequested || !ok || pd.ID != p.ID || pd.Browser == nil || pd.Browser.URL != testBrowserURL {
					t.Errorf("event %+v", ev)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no approval event")
			}
			if p.Kind != KindBrowser || p.Sandbox != "box" || p.Host != "github.com" || p.Port != BrowserPort || p.IP != "" || p.PathType != "" || p.State != StatePending {
				t.Errorf("pending %+v", p)
			}
			want := BrowserRequest{URL: testBrowserURL, Host: "github.com", Path: "/login/device", Login: false}
			if p.Browser == nil || *p.Browser != want {
				t.Errorf("browser %+v, want %+v", p.Browser, want)
			}
			if p.SSH != nil || p.Process == nil || p.Process.Command != "gh auth login" {
				t.Errorf("pending %+v", p)
			}
			for _, w := range []string{warnBrowserGuest, warnBrowserLogin, "later URLs to github.com"} {
				if !strings.Contains(p.Warning, w) {
					t.Errorf("warning %q, want %q", p.Warning, w)
				}
			}

			got, err := m.Answer(p.ID, tt.answer)
			if tt.wantErr != "" {
				if !errors.Is(err, ErrInvalidAnswer) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Answer: %v, want %q", err, tt.wantErr)
				}
				// The approval still waits.
				if len(m.List()) != 1 {
					t.Fatal("a refused answer ended the approval")
				}
				return
			}
			if err != nil {
				t.Fatalf("Answer: %v", err)
			}
			if got.State != tt.state || got.Browser == nil {
				t.Errorf("answer %+v", got)
			}
			r := recvSign(t, ch)
			if r.err != nil || r.allow != tt.allow || r.scope != tt.scope {
				t.Errorf("AskBrowser = %v %q %v, want %v %q", r.allow, r.scope, r.err, tt.allow, tt.scope)
			}
			if n := len(rules.all()); n != 0 {
				t.Errorf("a browser answer added %d rules", n)
			}
			if len(m.List()) != 0 {
				t.Error("the approval still waits")
			}
		})
	}
}

// AskBrowser refuses a request with no sandbox or with a URL that is not
// a clean https URL. It never cuts the URL.
func TestAskBrowserChecks(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	long := "https://example.com/" + strings.Repeat("a", guestproto.MaxBrowserURL-len("https://example.com/"))
	bad := []Request{
		{Sandbox: "box"},
		browserReq("", testBrowserURL, false),
		browserReq("box", "", false),
		browserReq("box", "http://example.com/", false),
		browserReq("box", "https:example.com", false),
		browserReq("box", "https:///x", false),
		browserReq("box", "https://user@example.com/", false),
		browserReq("box", "https://example.com:8443/", false),
		browserReq("box", "https://example.com:/", false),
		browserReq("box", "https://example.com/\x1b[2J", false),
		browserReq("box", "https://example.com/\u202e", false),
		browserReq("box", "https://example.com/\xff", false),
		browserReq("box", long+"a", false),
	}
	for _, req := range bad {
		allow, scope, err := m.AskBrowser(context.Background(), req)
		if allow || scope != ScopeOnce || !errors.Is(err, ErrInvalidBrowserRequest) {
			t.Errorf("AskBrowser(%+v) = %v %q %v, want ErrInvalidBrowserRequest", req.Browser, allow, scope, err)
		}
		if err != nil && (strings.Contains(err.Error(), "example.com") || strings.Contains(err.Error(), "github")) {
			t.Errorf("the error %q quotes the URL", err)
		}
	}
	if n := len(m.List()); n != 0 {
		t.Fatalf("%d approvals wait after bad requests", n)
	}

	// A long URL stays whole, and a port 443 goes from the host.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := askBrowserAsync(m, ctx, browserReq("box", long, true))
	ch2 := askBrowserAsync(m, ctx, browserReq("box", "https://Example.COM:443/a%20b?x=1", true))
	list := waitPending(t, m, 2)
	byURL := map[string]Pending{}
	for _, p := range list {
		byURL[p.Browser.URL] = p
	}
	if p := byURL[long]; p.Browser == nil || p.Browser.URL != long || len(p.Browser.Path) != len(long)-len("https://example.com") {
		t.Errorf("the long URL was changed: %d bytes", len(p.Browser.URL))
	}
	p := byURL["https://Example.COM:443/a%20b?x=1"]
	if p.Browser == nil || p.Browser.Host != "example.com" || p.Host != "example.com" || p.Browser.Path != "/a%20b" || !p.Browser.Login {
		t.Errorf("pending %+v %+v", p, p.Browser)
	}
	if strings.Contains(p.Warning, warnBrowserLogin) {
		t.Errorf("the warning of a login URL says that it is not one: %q", p.Warning)
	}
	cancel()
	for _, c := range []<-chan signOutcome{ch, ch2} {
		if r := recvSign(t, c); r.allow || !errors.Is(r.err, context.Canceled) {
			t.Errorf("AskBrowser after cancel = %+v", r)
		}
	}
}

// A browser request never joins another, and counts in the limit of each
// sandbox with the other kinds.
func TestBrowserNoJoinAndLimit(t *testing.T) {
	m := NewManager(Options{Rules: &fakeRules{}, Timeout: func() time.Duration { return time.Minute }, MaxPendingPerSandbox: 3})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := askBrowserAsync(m, ctx, browserReq("box", testBrowserURL, false))
	b := askBrowserAsync(m, ctx, browserReq("box", testBrowserURL, false))
	s := askSignAsync(m, ctx, signReq("box"))
	list := waitPending(t, m, 3)
	if list[0].ID == list[1].ID {
		t.Fatal("two browser requests joined")
	}
	allow, scope, err := m.AskBrowser(ctx, browserReq("box", testBrowserURL, false))
	if allow || scope != ScopeOnce || !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("AskBrowser over the limit = %v %q %v", allow, scope, err)
	}
	// Another sandbox has its own limit.
	o := askBrowserAsync(m, ctx, browserReq("other", testBrowserURL, false))
	waitPending(t, m, 4)
	cancel()
	for _, c := range []<-chan signOutcome{a, b, s, o} {
		recvSign(t, c)
	}
	if n := len(m.List()); n != 0 {
		t.Errorf("%d approvals wait after the callers ended", n)
	}
}

// The timeout is a deny, and ctx that ends gives the state "expired".
func TestBrowserTimeoutAndExpire(t *testing.T) {
	bus := events.NewBus(0)
	evs, cancelSub := bus.Subscribe(events.Filter{Types: []string{events.TypeApprovalResolved}})
	defer cancelSub()
	m := newTestManager(&fakeRules{}, bus, 50*time.Millisecond)
	allow, scope, err := m.AskBrowser(context.Background(), browserReq("box", testBrowserURL, false))
	if allow || scope != ScopeOnce || err != nil {
		t.Fatalf("AskBrowser at the timeout = %v %q %v", allow, scope, err)
	}
	select {
	case ev := <-evs:
		if p, ok := ev.Data.(Pending); !ok || p.State != StateExpired || p.Kind != KindBrowser {
			t.Errorf("event %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no resolved event")
	}

	m = newTestManager(&fakeRules{}, bus, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	ch := askBrowserAsync(m, ctx, browserReq("box", testBrowserURL, false))
	waitPending(t, m, 1)
	cancel()
	if r := recvSign(t, ch); r.allow || !errors.Is(r.err, context.Canceled) {
		t.Fatalf("AskBrowser after cancel = %+v", r)
	}
	select {
	case ev := <-evs:
		if p, ok := ev.Data.(Pending); !ok || p.State != StateExpired {
			t.Errorf("event %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no resolved event")
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, _, err := m.AskBrowser(ctx, browserReq("box", testBrowserURL, false)); !errors.Is(err, context.Canceled) {
		t.Errorf("AskBrowser with an ended ctx: %v", err)
	}
}

// Ask takes no browser request, and a network approval has no browser
// data.
func TestAskRefusesBrowserKind(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	req := browserReq("box", testBrowserURL, false)
	req.Kind, req.Host, req.Port = KindBrowser, "github.com", 443
	if a, rule := m.Ask(context.Background(), req); a != policy.Deny || rule != policy.RuleApprovalDenied {
		t.Fatalf("Ask with the browser kind = %s %s", a, rule)
	}
	req.Kind = ""
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Ask(ctx, req)
	}()
	p := waitPending(t, m, 1)[0]
	if p.Kind != KindNetwork || p.Browser != nil {
		t.Errorf("network approval %+v", p)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Deny}); err != nil {
		t.Fatal(err)
	}
	<-done
}

// List returns copies: a change of a listed approval does not change the
// approval.
func TestBrowserPendingCopy(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := askBrowserAsync(m, ctx, browserReq("box", testBrowserURL, false))
	p := waitPending(t, m, 1)[0]
	p.Browser.URL = "https://evil.example/"
	if q := m.List()[0]; q.Browser.URL != testBrowserURL {
		t.Fatalf("List gave the inner data: %q", q.Browser.URL)
	}
	b, err := json.Marshal(m.List()[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"browser":{"url":"https://github.com/login/device?code=ABCD-1234\u0026state=s1","host":"github.com","path":"/login/device","login":false}`) {
		t.Errorf("JSON %s", b)
	}
	cancel()
	recvSign(t, ch)
}
