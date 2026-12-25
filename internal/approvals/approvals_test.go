package approvals

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// fakeRules records the rules that the manager adds.
type fakeRules struct {
	mu    sync.Mutex
	rules []policy.Rule
	err   error
}

func (f *fakeRules) AddRule(r policy.Rule) (policy.Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return policy.Rule{}, f.err
	}
	r.ID = "r-test" + string(rune('0'+len(f.rules)))
	f.rules = append(f.rules, r)
	return r, nil
}

func (f *fakeRules) all() []policy.Rule {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]policy.Rule(nil), f.rules...)
}

type result struct {
	action policy.Action
	ruleID string
}

func askAsync(m *Manager, ctx context.Context, req Request) <-chan result {
	ch := make(chan result, 1)
	go func() {
		a, id := m.Ask(ctx, req)
		ch <- result{a, id}
	}()
	return ch
}

// waitPending waits until n approvals wait.
func waitPending(t *testing.T, m *Manager, n int) []Pending {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		list := m.List()
		if len(list) == n {
			return list
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d approvals wait, want %d", len(list), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func recv(t *testing.T, ch <-chan result) result {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("Ask did not return")
		return result{}
	}
}

func newTestManager(rules RuleAdder, bus *events.Bus, timeout time.Duration) *Manager {
	return NewManager(Options{Rules: rules, Bus: bus, Timeout: func() time.Duration { return timeout }})
}

func TestAnswerScopes(t *testing.T) {
	tests := []struct {
		name    string
		answer  Answer
		action  policy.Action
		ruleID  string
		state   string
		rule    bool
		sandbox string
	}{
		{"allow once", Answer{Decision: policy.Allow, Scope: ScopeOnce}, policy.Allow, policy.RuleApprovalOnce, StateAllowed, false, ""},
		{"allow default scope", Answer{Decision: policy.Allow}, policy.Allow, policy.RuleApprovalOnce, StateAllowed, false, ""},
		{"allow sandbox", Answer{Decision: policy.Allow, Scope: ScopeSandbox}, policy.Allow, "r-test0", StateAllowed, true, "box"},
		{"allow always", Answer{Decision: policy.Allow, Scope: ScopeAlways}, policy.Allow, "r-test0", StateAllowed, true, ""},
		{"deny", Answer{Decision: policy.Deny}, policy.Deny, policy.RuleApprovalDenied, StateDenied, false, ""},
		{"deny once", Answer{Decision: policy.Deny, Scope: ScopeOnce}, policy.Deny, policy.RuleApprovalDenied, StateDenied, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules := &fakeRules{}
			bus := events.NewBus(0)
			evs, cancel := bus.Subscribe(events.Filter{})
			defer cancel()
			m := newTestManager(rules, bus, time.Minute)
			ch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "api.stripe.com", IP: netip.MustParseAddr("1.2.3.4"), Port: 443, PathType: "forward"})
			list := waitPending(t, m, 1)
			p := list[0]
			if len(p.ID) != 12 || strings.Trim(p.ID, "0123456789abcdef") != "" {
				t.Errorf("ID %q is not 12 hex digits", p.ID)
			}
			if p.Sandbox != "box" || p.Host != "api.stripe.com" || p.IP != "1.2.3.4" || p.Port != 443 || p.State != StatePending || p.PathType != "forward" {
				t.Errorf("pending %+v", p)
			}
			if !p.ExpiresAt.After(p.CreatedAt) {
				t.Errorf("expires %v, created %v", p.ExpiresAt, p.CreatedAt)
			}
			// A plain host and port are not unusual.
			if p.Warning != "" {
				t.Errorf("warning %q", p.Warning)
			}

			got, err := m.Answer(p.ID, tt.answer)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != tt.state {
				t.Errorf("state %s, want %s", got.State, tt.state)
			}
			r := recv(t, ch)
			if r.action != tt.action || r.ruleID != tt.ruleID {
				t.Errorf("Ask = %s %s, want %s %s", r.action, r.ruleID, tt.action, tt.ruleID)
			}
			added := rules.all()
			if tt.rule {
				if len(added) != 1 {
					t.Fatalf("%d rules added", len(added))
				}
				want := policy.Rule{ID: "r-test0", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"api.stripe.com:443"}, Sandbox: tt.sandbox, Source: policy.SourceApproval}
				if a := added[0]; a.ID != want.ID || a.Action != want.Action || a.Kind != want.Kind || len(a.Hosts) != 1 || a.Hosts[0] != want.Hosts[0] || a.Sandbox != want.Sandbox || a.Source != want.Source {
					t.Errorf("rule %+v, want %+v", a, want)
				}
			} else if len(added) != 0 {
				t.Errorf("rules added: %+v", added)
			}
			if n := len(m.List()); n != 0 {
				t.Errorf("%d approvals wait after the answer", n)
			}
			if _, err := m.Answer(p.ID, tt.answer); !errors.Is(err, ErrNotFound) {
				t.Errorf("second answer: %v", err)
			}

			// Events: requested, then resolved.
			var types []string
			for len(types) < 2 {
				select {
				case ev := <-evs:
					types = append(types, ev.Type)
					pd, ok := ev.Data.(Pending)
					if !ok || pd.ID != p.ID || ev.Sandbox != "box" {
						t.Errorf("event %+v", ev)
					}
					if ev.Type == events.TypeApprovalResolved && pd.State != tt.state {
						t.Errorf("resolved event state %s", pd.State)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("events %v", types)
				}
			}
			if types[0] != events.TypeApprovalRequested || types[1] != events.TypeApprovalResolved {
				t.Errorf("event types %v", types)
			}
		})
	}
}

// A deny adds no rule, so a lasting scope is an invalid answer, and the
// approval keeps waiting.
func TestDenyHasNoLastingScope(t *testing.T) {
	rules := &fakeRules{}
	m := newTestManager(rules, nil, time.Minute)
	ch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "evil.example.com", Port: 443, PathType: "forward"})
	p := waitPending(t, m, 1)[0]
	for _, sc := range []string{ScopeSandbox, ScopeAlways} {
		_, err := m.Answer(p.ID, Answer{Decision: policy.Deny, Scope: sc})
		if !errors.Is(err, ErrInvalidAnswer) || !strings.Contains(err.Error(), "scope must be once") {
			t.Errorf("deny %s: %v", sc, err)
		}
	}
	if n := len(m.List()); n != 1 {
		t.Fatalf("%d approvals wait, want 1", n)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Deny}); err != nil {
		t.Fatal(err)
	}
	if r := recv(t, ch); r.action != policy.Deny || r.ruleID != policy.RuleApprovalDenied {
		t.Errorf("Ask = %s %s", r.action, r.ruleID)
	}
	if added := rules.all(); len(added) != 0 {
		t.Errorf("rules added: %+v", added)
	}
}

func TestJoinAndShare(t *testing.T) { synctest.Test(t, testJoinAndShare) }

func testJoinAndShare(t *testing.T) {
	rules := &fakeRules{}
	m := newTestManager(rules, nil, time.Minute)
	req := Request{Sandbox: "box", Host: "api.stripe.com", Port: 443}
	var chans []<-chan result
	for range 4 {
		chans = append(chans, askAsync(m, context.Background(), req))
	}
	// Another port and another sandbox are other approvals.
	other := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "api.stripe.com", Port: 80})
	otherBox := askAsync(m, context.Background(), Request{Sandbox: "box2", Host: "api.stripe.com", Port: 443})
	list := waitPending(t, m, 3)
	var id string
	for _, p := range list {
		if p.Sandbox == "box" && p.Port == 443 {
			id = p.ID
		}
	}
	// All the callers of the joined approval wait now.
	synctest.Wait()
	if _, err := m.Answer(id, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); err != nil {
		t.Fatal(err)
	}
	for _, ch := range chans {
		if r := recv(t, ch); r.action != policy.Allow || r.ruleID != "r-test0" {
			t.Errorf("joined caller got %+v", r)
		}
	}
	if n := len(rules.all()); n != 1 {
		t.Errorf("%d rules for one answer", n)
	}
	waitPending(t, m, 2)
	for _, p := range m.List() {
		if _, err := m.Answer(p.ID, Answer{Decision: policy.Deny}); err != nil {
			t.Fatal(err)
		}
	}
	if r := recv(t, other); r.action != policy.Deny {
		t.Errorf("other port: %+v", r)
	}
	if r := recv(t, otherBox); r.action != policy.Deny {
		t.Errorf("other sandbox: %+v", r)
	}
}

func TestIPOnlyRequest(t *testing.T) {
	rules := &fakeRules{}
	m := newTestManager(rules, nil, time.Minute)
	ch := askAsync(m, context.Background(), Request{Sandbox: "box", IP: netip.MustParseAddr("2001:db8::1"), Port: 22})
	p := waitPending(t, m, 1)[0]
	if p.Host != "" || p.IP != "2001:db8::1" || !strings.HasPrefix(p.Warning, "The host name is not known. A rule allows the IP address only.") {
		t.Errorf("pending %+v", p)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeAlways}); err != nil {
		t.Fatal(err)
	}
	recv(t, ch)
	if r := rules.all(); len(r) != 1 || r[0].Hosts[0] != "[2001:db8::1]:22" || r[0].Sandbox != "" {
		t.Errorf("rule %+v", r)
	}

	ch = askAsync(m, context.Background(), Request{Sandbox: "box", IP: netip.MustParseAddr("::ffff:8.8.8.8"), Port: 53})
	p = waitPending(t, m, 1)[0]
	if p.IP != "8.8.8.8" {
		t.Errorf("IP %q", p.IP)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); err != nil {
		t.Fatal(err)
	}
	recv(t, ch)
	if r := rules.all(); len(r) != 2 || r[1].Hosts[0] != "8.8.8.8:53" || r[1].Sandbox != "box" {
		t.Errorf("rule %+v", r)
	}
}

func TestTimeout(t *testing.T) { synctest.Test(t, testTimeout) }

func testTimeout(t *testing.T) {
	bus := events.NewBus(0)
	evs, cancel := bus.Subscribe(events.Filter{Types: []string{events.TypeApprovalResolved}})
	defer cancel()
	m := newTestManager(&fakeRules{}, bus, 50*time.Millisecond)
	start := time.Now()
	a, id := m.Ask(context.Background(), Request{Sandbox: "box", Host: "slow.example", Port: 443})
	if a != policy.Deny || id != policy.RuleApprovalTimeout {
		t.Errorf("Ask = %s %s", a, id)
	}
	if d := time.Since(start); d != 50*time.Millisecond {
		t.Errorf("Ask returned after %v", d)
	}
	select {
	case ev := <-evs:
		if p := ev.Data.(Pending); p.State != StateExpired {
			t.Errorf("state %s", p.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no resolved event")
	}
	if len(m.List()) != 0 {
		t.Error("an expired approval still waits")
	}
}

// TestDenyReason checks that each cause of a deny has its own text.
func TestDenyReason(t *testing.T) {
	m := NewManager(Options{Timeout: func() time.Duration { return 45 * time.Second }, MaxPendingPerSandbox: 7})
	for id, want := range map[string]string{
		policy.RuleApprovalDenied:  "The user denied the connection.",
		policy.RuleApprovalTimeout: "did not answer the approval in 45s",
		policy.RuleApprovalLimit:   "7 approvals already wait",
	} {
		if got := m.DenyReason(id); !strings.Contains(got, want) {
			t.Errorf("%s: %q", id, got)
		}
	}
}

func TestDefaultTimeout(t *testing.T) {
	m := NewManager(Options{})
	ch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "a.example", Port: 443})
	p := waitPending(t, m, 1)[0]
	if d := p.ExpiresAt.Sub(p.CreatedAt); d != 30*time.Second {
		t.Errorf("default timeout %v", d)
	}
	m.Answer(p.ID, Answer{Decision: policy.Deny}) //nolint:errcheck // The test checks the result of Ask.
	recv(t, ch)
}

func TestContextEnd(t *testing.T) { synctest.Test(t, testContextEnd) }

func testContextEnd(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	ch := askAsync(m, ctx, Request{Sandbox: "box", Host: "a.example", Port: 443})
	waitPending(t, m, 1)
	cancel()
	if r := recv(t, ch); r.action != policy.Deny || r.ruleID != policy.RuleApprovalDenied {
		t.Errorf("Ask = %+v", r)
	}
	// The approval stays, so that the user can still add a rule.
	p := waitPending(t, m, 1)[0]
	// A new connection joins it.
	ch2 := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "a.example", Port: 443})
	synctest.Wait()
	if n := len(m.List()); n != 1 {
		t.Errorf("%d approvals", n)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow}); err != nil {
		t.Fatal(err)
	}
	if r := recv(t, ch2); r.action != policy.Allow || r.ruleID != policy.RuleApprovalOnce {
		t.Errorf("Ask = %+v", r)
	}
	// A context that already ended gets deny at once.
	done, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if a, _ := m.Ask(done, Request{Sandbox: "box", Host: "b.example", Port: 443}); a != policy.Deny {
		t.Errorf("Ask with an ended context = %s", a)
	}
	if n := len(m.List()); n != 0 {
		t.Errorf("%d approvals after an ended context", n)
	}
}

func TestRateLimit(t *testing.T) { synctest.Test(t, testRateLimit) }

func testRateLimit(t *testing.T) {
	m := NewManager(Options{Rules: &fakeRules{}, Timeout: func() time.Duration { return time.Minute }, MaxPendingPerSandbox: 3})
	var chans []<-chan result
	for _, h := range []string{"a.example", "b.example", "c.example"} {
		chans = append(chans, askAsync(m, context.Background(), Request{Sandbox: "box", Host: h, Port: 443}))
	}
	waitPending(t, m, 3)
	start := time.Now()
	a, id := m.Ask(context.Background(), Request{Sandbox: "box", Host: "d.example", Port: 443})
	if a != policy.Deny || id != policy.RuleApprovalLimit || time.Since(start) != 0 {
		t.Errorf("fourth Ask = %s %s after %v", a, id, time.Since(start))
	}
	// A request that joins an approval is not limited.
	join := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "a.example", Port: 443})
	// Another sandbox has its own limit.
	other := askAsync(m, context.Background(), Request{Sandbox: "box2", Host: "a.example", Port: 443})
	waitPending(t, m, 4)
	// The approval of the other sandbox can come first. An answer before
	// the join gives the join its own approval.
	synctest.Wait()
	for _, p := range m.List() {
		if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow}); err != nil {
			t.Fatal(err)
		}
	}
	for _, ch := range append(chans, join, other) {
		if r := recv(t, ch); r.action != policy.Allow {
			t.Errorf("Ask = %+v", r)
		}
	}
	// The limit is free again.
	ch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "e.example", Port: 443})
	p := waitPending(t, m, 1)[0]
	m.Answer(p.ID, Answer{Decision: policy.Deny}) //nolint:errcheck // The test checks the result of Ask.
	recv(t, ch)
}

func TestAnswerErrors(t *testing.T) {
	rules := &fakeRules{err: errors.New("conflict")}
	m := newTestManager(rules, nil, time.Minute)
	if _, err := m.Answer("000000000000", Answer{Decision: policy.Allow}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown ID: %v", err)
	}
	ch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "a.example", Port: 443})
	p := waitPending(t, m, 1)[0]
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Ask}); !errors.Is(err, ErrInvalidAnswer) {
		t.Errorf("decision ask: %v", err)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: "forever"}); !errors.Is(err, ErrInvalidAnswer) {
		t.Errorf("unknown scope: %v", err)
	}
	// A failed rule keeps the approval, so that the user can answer again.
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeAlways}); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Errorf("failed rule: %v", err)
	}
	if n := len(m.List()); n != 1 {
		t.Fatalf("%d approvals after a failed answer", n)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeOnce}); err != nil {
		t.Fatal(err)
	}
	if r := recv(t, ch); r.action != policy.Allow {
		t.Errorf("Ask = %+v", r)
	}

	// With no rule store, only "once" and deny work.
	m2 := NewManager(Options{Timeout: func() time.Duration { return time.Minute }})
	ch = askAsync(m2, context.Background(), Request{Sandbox: "box", Host: "a.example", Port: 443})
	p = waitPending(t, m2, 1)[0]
	if _, err := m2.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); err == nil {
		t.Error("rule with no store")
	}
	m2.Answer(p.ID, Answer{Decision: policy.Deny}) //nolint:errcheck // The test checks the result of Ask.
	recv(t, ch)
}

func TestBadRequests(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	for _, req := range []Request{
		{Sandbox: "box", Port: 443},
		{Host: "a.example", Port: 443},
	} {
		if a, id := m.Ask(context.Background(), req); a != policy.Deny || id != policy.RuleApprovalDenied {
			t.Errorf("Ask(%+v) = %s %s", req, a, id)
		}
	}
}

func TestProcessInfoIsCleaned(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	pi := &ProcessInfo{PID: 42, Command: "curl\x1b[31m evil\n" + strings.Repeat("x", 1000), User: "agent\x00"}
	ch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "a.example", Port: 443, Process: pi})
	p := waitPending(t, m, 1)[0]
	if p.Process == nil || p.Process.PID != 42 || strings.ContainsAny(p.Process.Command, "\x1b\n") || len(p.Process.Command) > maxProcessText || p.Process.User != "agent?" {
		t.Errorf("process %+v", p.Process)
	}
	// List returns copies.
	p.Process.Command = "changed"
	if m.List()[0].Process.Command == "changed" {
		t.Error("List returned shared data")
	}
	m.Answer(p.ID, Answer{Decision: policy.Deny}) //nolint:errcheck // The test checks the result of Ask.
	recv(t, ch)
}

func TestListOrder(t *testing.T) { synctest.Test(t, testListOrder) }

func testListOrder(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	var chans []<-chan result
	for _, h := range []string{"a.example", "b.example", "c.example"} {
		chans = append(chans, askAsync(m, context.Background(), Request{Sandbox: "box", Host: h, Port: 443}))
		waitPending(t, m, len(chans))
		time.Sleep(2 * time.Millisecond)
	}
	list := m.List()
	for i, h := range []string{"a.example", "b.example", "c.example"} {
		if list[i].Host != h {
			t.Errorf("list[%d] = %s, want %s", i, list[i].Host, h)
		}
	}
	for _, p := range list {
		m.Answer(p.ID, Answer{Decision: policy.Deny}) //nolint:errcheck // The test checks the result of Ask.
	}
	for _, ch := range chans {
		recv(t, ch)
	}
}

func TestWithPolicyEngine(t *testing.T) {
	e, err := policy.NewEngine(policy.Options{Path: t.TempDir() + "/policy.yaml", Approvals: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{Rules: e, Timeout: func() time.Duration { return time.Minute }})
	req := policy.Request{Sandbox: "box", Host: "api.stripe.com", Port: 443}
	if d := e.Decide(context.Background(), req); d.Action != policy.Ask {
		t.Fatalf("decision %+v", d)
	}
	ch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "api.stripe.com", Port: 443})
	p := waitPending(t, m, 1)[0]
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); err != nil {
		t.Fatal(err)
	}
	r := recv(t, ch)
	d := e.Decide(context.Background(), req)
	if d.Action != policy.Allow || d.RuleID != r.ruleID || d.Rule.Source != policy.SourceApproval {
		t.Errorf("decision after the answer %+v, Ask gave %+v", d, r)
	}
	if d := e.Decide(context.Background(), policy.Request{Sandbox: "other", Host: "api.stripe.com", Port: 443}); d.Action != policy.Ask {
		t.Errorf("the sandbox rule applies to another sandbox: %+v", d)
	}
}

// The approval kinds keep the values that the API shows.
func TestKindValues(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{KindNetwork, "network"},
		{KindSSHSign, "ssh-sign"},
		{KindBrowser, "browser"},
		{KindKit, "kit"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

// Only an unusual request has a warning, so that a warning has a meaning.
func TestNetworkWarning(t *testing.T) {
	for _, tt := range []struct {
		p    Pending
		want string
	}{
		{Pending{Host: "api.example.com", Port: 443}, ""},
		{Pending{Host: "db.example.com", Port: 5432}, ""},
		{Pending{Host: "notxn--a.example.com", Port: 443}, ""},
		{Pending{Host: "XN--80ak6aa92e.example", Port: 443}, warnPunycode},
		{Pending{Host: "www.xn--80ak6aa92e.example", Port: 443}, warnPunycode},
		{Pending{IP: "192.0.2.7", Port: 22}, warnNoHost + " An answer allows only 192.0.2.7 on port 22."},
	} {
		if got := warning(tt.p); got != tt.want {
			t.Errorf("warning of %s%s = %q, want %q", tt.p.Host, tt.p.IP, got, tt.want)
		}
	}
}
