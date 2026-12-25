package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sshagent"
)

// fakeOrgWatcher is an orgWatcher for the tests. set changes its state, and
// the next Reload calls OnChange, as the real watcher does after a check
// that finds a change.
type fakeOrgWatcher struct {
	opts orgpolicy.WatchOptions

	mu      sync.Mutex
	b       *orgpolicy.Bundle
	st      orgpolicy.Status
	pending bool
	reloads int

	runs atomic.Int32
}

func (f *fakeOrgWatcher) Current() (*orgpolicy.Bundle, orgpolicy.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.b, f.st
}

func (f *fakeOrgWatcher) Reload() (*orgpolicy.Bundle, orgpolicy.Status) {
	f.mu.Lock()
	f.reloads++
	b, st, changed := f.b, f.st, f.pending
	f.pending = false
	f.mu.Unlock()
	if changed && f.opts.OnChange != nil {
		f.opts.OnChange(b, st)
	}
	return b, st
}

func (f *fakeOrgWatcher) Run(ctx context.Context) {
	f.runs.Add(1)
	<-ctx.Done()
}

// set changes the state. The next Reload applies it.
func (f *fakeOrgWatcher) set(b *orgpolicy.Bundle, st orgpolicy.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.b, f.st, f.pending = b, st, true
}

func (f *fakeOrgWatcher) reloadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reloads
}

// useFakeOrgWatcher makes newOrgPolicy use a fake watcher with the state
// st until the test ends.
func useFakeOrgWatcher(t *testing.T, b *orgpolicy.Bundle, st orgpolicy.Status) *fakeOrgWatcher {
	t.Helper()
	f := &fakeOrgWatcher{b: b, st: st}
	old := newOrgWatcher
	newOrgWatcher = func(o orgpolicy.WatchOptions) orgWatcher {
		f.opts = o
		return f
	}
	t.Cleanup(func() { newOrgWatcher = old })
	return f
}

// testOrgBundle returns an active bundle with an allow rule and a deny
// rule. It has no decision hooks, so that a decision makes no request.
func testOrgBundle(approvalsOff bool) (*orgpolicy.Bundle, orgpolicy.Status) {
	issued := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	sw := orgpolicy.SwitchAllowed
	if approvalsOff {
		sw = orgpolicy.SwitchOff
	}
	b := &orgpolicy.Bundle{
		KeyID:  "0123456789abcdef",
		Digest: "sha256:" + strings.Repeat("cd", 32),
		Doc: orgpolicy.Document{
			Metadata: orgpolicy.Metadata{Name: "acme", Serial: 4, Issued: issued, Expires: issued.AddDate(0, 2, 0)},
			Network: orgpolicy.Network{
				Mode:      orgpolicy.ModeClosed,
				MaxPreset: orgpolicy.PresetBalanced,
				Approvals: sw,
				Rules: []orgpolicy.Rule{
					{ID: "allow", Action: "allow", Kind: "network", Hosts: []string{"allowed.example"}},
					{Action: "deny", Kind: "network", Hosts: []string{"denied.example"}},
				},
			},
			Sandboxes: orgpolicy.Sandboxes{Docker: orgpolicy.SwitchOff},
		},
	}
	st := orgpolicy.Status{
		State: orgpolicy.StateActive, Dir: "/etc/sandpit/org-policy", Name: "acme", Serial: 4,
		Issued: issued, Expires: issued.AddDate(0, 2, 0), KeyID: b.KeyID, Digest: b.Digest,
	}
	return b, st
}

// orgTestEnv is an organisation policy with a fake watcher, a policy engine
// and an event bus.
type orgTestEnv struct {
	op  *orgPolicy
	w   *fakeOrgWatcher
	eng *policy.Engine
	bus *events.Bus
	ch  <-chan events.Event
}

func newOrgTestEnv(t *testing.T, b *orgpolicy.Bundle, st orgpolicy.Status) *orgTestEnv {
	t.Helper()
	w := useFakeOrgWatcher(t, b, st)
	eng, err := policy.NewEngine(policy.Options{Path: filepath.Join(t.TempDir(), "policy.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(256)
	ch, cancel := bus.Subscribe(events.Filter{Types: []string{events.TypeOrgPolicy, events.TypeAlert}})
	t.Cleanup(cancel)
	op := newOrgPolicy(orgOptions{Dir: t.TempDir(), Engine: eng, Bus: bus})
	t.Cleanup(op.close)
	return &orgTestEnv{op: op, w: w, eng: eng, bus: bus, ch: ch}
}

// next returns the events that the bus has now.
func (e *orgTestEnv) next() []events.Event {
	var out []events.Event
	for {
		select {
		case ev := <-e.ch:
			out = append(out, ev)
		default:
			return out
		}
	}
}

// decide returns the decision of the engine for a connection to host.
func (e *orgTestEnv) decide(host string) policy.Decision {
	return e.eng.Decide(context.Background(), policy.Request{Sandbox: "box", Host: host, Port: 443, Phase: policy.PhaseConnection})
}

// wantEvents checks the types of evs, and returns the org.policy event and
// the alert (zero values when absent).
func wantEvents(t *testing.T, evs []events.Event, types ...string) (events.OrgPolicyEvent, events.Alert) {
	t.Helper()
	var got []string
	var ev events.OrgPolicyEvent
	var al events.Alert
	for _, e := range evs {
		got = append(got, e.Type)
		switch d := e.Data.(type) {
		case events.OrgPolicyEvent:
			ev = d
		case events.Alert:
			al = d
		}
	}
	if strings.Join(got, ",") != strings.Join(types, ",") {
		t.Fatalf("events %v, want %v", got, types)
	}
	return ev, al
}

func TestOrgFor(t *testing.T) {
	if o := orgFor(nil, orgpolicy.Status{State: orgpolicy.StateNone}, slog.New(slog.DiscardHandler)); o != nil {
		t.Errorf("none: %+v", o)
	}
	if o := orgFor(nil, orgpolicy.Status{State: orgpolicy.StateExpired, Name: "acme", Serial: 2}, slog.New(slog.DiscardHandler)); o == nil || o.State != policy.OrgExpired || o.Name != "acme" || o.Serial != 2 {
		t.Errorf("expired: %+v", o)
	}
	if o := orgFor(nil, orgpolicy.Status{State: orgpolicy.StateInvalid}, slog.New(slog.DiscardHandler)); o == nil || o.State != policy.OrgInvalid {
		t.Errorf("invalid: %+v", o)
	}
	// An active state with no bundle fails closed.
	if o := orgFor(nil, orgpolicy.Status{State: orgpolicy.StateActive}, slog.New(slog.DiscardHandler)); o == nil || o.State != policy.OrgInvalid {
		t.Errorf("active with no bundle: %+v", o)
	}
	b, st := testOrgBundle(true)
	b.Doc.Network.DecisionHooks = []config.DecisionHook{
		{URL: "https://hook.example/decide", Timeout: config.Duration(2 * time.Second)},
		{Exec: "/usr/local/bin/hook"},
	}
	o := orgFor(b, st, slog.New(slog.DiscardHandler))
	if o.State != policy.OrgActive || o.Name != "acme" || o.Serial != 4 || o.Mode != policy.OrgModeClosed ||
		o.Preset != "" || o.MaxPreset != policy.PresetBalanced || o.Approvals != policy.OrgApprovalsOff {
		t.Errorf("active: %+v", o)
	}
	if len(o.Rules) != 2 || len(o.DecisionHooks) != 2 {
		t.Fatalf("rules %+v, hooks %d", o.Rules, len(o.DecisionHooks))
	}
	for _, r := range o.Rules {
		if r.Source != policy.SourceOrg || !r.Locked || r.Sandbox != "" {
			t.Errorf("rule %+v", r)
		}
	}
	// The rules are copies.
	o.Rules[0].Hosts[0] = "changed.example"
	if b.Doc.Network.Rules[0].Hosts[0] != "allowed.example" {
		t.Error("orgFor shares the hosts of the bundle")
	}
	b2, st2 := testOrgBundle(false)
	if o := orgFor(b2, st2, slog.New(slog.DiscardHandler)); o.Approvals != policy.OrgApprovalsAllowed {
		t.Errorf("approvals %q", o.Approvals)
	}
}

// TestOrgPolicyApply checks each change of state: the policy engine, the
// limits of the manager, the events and the alerts.
func TestOrgPolicyApply(t *testing.T) {
	e := newOrgTestEnv(t, nil, orgpolicy.Status{State: orgpolicy.StateNone, Dir: "/etc/sandpit/org-policy"})
	// No organisation policy: no event, no layer, no limits.
	if evs := e.next(); len(evs) != 0 {
		t.Errorf("events at the start %v", evs)
	}
	if e.eng.Org() != nil || e.op.Constraints() != nil || e.op.approvalsOff() {
		t.Error("an organisation policy with the state none")
	}
	if d := e.decide("example.com"); d.FromOrg() {
		t.Errorf("decision %+v", d)
	}

	// A valid bundle.
	b, st := testOrgBundle(true)
	e.w.set(b, st)
	if _, got := e.op.Reload(); got != st {
		t.Errorf("reload %+v", got)
	}
	ev, _ := wantEvents(t, e.next(), events.TypeOrgPolicy)
	if ev.State != "active" || ev.Name != "acme" || ev.Serial != 4 || ev.Error != "" {
		t.Errorf("event %+v", ev)
	}
	if o := e.eng.Org(); o == nil || o.State != policy.OrgActive || len(o.Rules) != 2 {
		t.Errorf("engine %+v", o)
	}
	if c := e.op.Constraints(); c == nil || c.FailClosed() || c.DockerAllowed() {
		t.Errorf("constraints %+v", c)
	}
	if !e.op.approvalsOff() {
		t.Error("approvals are on")
	}
	if d := e.decide("allowed.example"); d.Action != policy.Allow || !d.FromOrg() {
		t.Errorf("allowed: %+v", d)
	}
	if d := e.decide("other.example"); d.Action != policy.Deny || d.RuleID != policy.RuleOrgNotAllowed {
		t.Errorf("other: %+v", d)
	}
	if cb, cst := e.op.Current(); cb != b || cst != st {
		t.Errorf("current %v %+v", cb, cst)
	}

	// The same state again: no event.
	e.w.set(b, st)
	e.op.Reload()
	if evs := e.next(); len(evs) != 0 {
		t.Errorf("events for the same state %v", evs)
	}

	// The bundle expires: the daemon fails closed.
	exp := st
	exp.State = orgpolicy.StateExpired
	exp.Error = "the policy expired"
	e.w.set(nil, exp)
	e.op.Reload()
	ev, al := wantEvents(t, e.next(), events.TypeOrgPolicy, events.TypeAlert)
	if ev.State != "expired" || ev.Error != "the policy expired" {
		t.Errorf("event %+v", ev)
	}
	if al.Kind != events.AlertOrgPolicy || !strings.Contains(al.Message, "expired on ") || !strings.Contains(al.Message, "sandpit policy org show") ||
		al.Details["state"] != "expired" || al.Details["name"] != "acme" || al.Details["serial"] != "4" {
		t.Errorf("alert %+v", al)
	}
	if o := e.eng.Org(); o == nil || o.State != policy.OrgExpired {
		t.Errorf("engine %+v", o)
	}
	if d := e.decide("allowed.example"); d.Action != policy.Deny || d.RuleID != policy.RuleOrgInvalid {
		t.Errorf("fail closed: %+v", d)
	}
	if c := e.op.Constraints(); !c.FailClosed() || c.BackendAllowed("gvisor") {
		t.Errorf("constraints %+v", c)
	}
	if !e.op.approvalsOff() {
		t.Error("approvals are on while the daemon fails closed")
	}
	if cb, _ := e.op.Current(); cb != nil {
		t.Error("a bundle while the state is expired")
	}

	// No policy again: the layer goes away.
	e.w.set(nil, orgpolicy.Status{State: orgpolicy.StateNone, Dir: "/etc/sandpit/org-policy"})
	e.op.Reload()
	ev, _ = wantEvents(t, e.next(), events.TypeOrgPolicy)
	if ev.State != "none" {
		t.Errorf("event %+v", ev)
	}
	if e.eng.Org() != nil || e.op.Constraints() != nil {
		t.Error("the organisation policy stays")
	}
}

// TestOrgPolicyEngineRefuses checks that the daemon fails closed when the
// policy engine refuses an active bundle.
func TestOrgPolicyEngineRefuses(t *testing.T) {
	b, st := testOrgBundle(false)
	b.Doc.Network.Rules = append(b.Doc.Network.Rules, orgpolicy.Rule{Action: "allow", Kind: "network", Hosts: []string{"bad host\x1b[2J"}})
	e := newOrgTestEnv(t, b, st)
	ev, al := wantEvents(t, e.next(), events.TypeOrgPolicy, events.TypeAlert)
	if ev.State != "invalid" || !strings.Contains(ev.Error, "the policy engine refused") || strings.ContainsRune(ev.Error, 0x1b) {
		t.Errorf("event %+v", ev)
	}
	if al.Kind != events.AlertOrgPolicy || !strings.Contains(al.Message, "is not valid") {
		t.Errorf("alert %+v", al)
	}
	cb, cst := e.op.Current()
	if cb != nil || cst.State != orgpolicy.StateInvalid || cst.Name != "acme" {
		t.Errorf("current %v %+v", cb, cst)
	}
	if !e.op.Constraints().FailClosed() {
		t.Error("the manager limits do not fail closed")
	}
	if d := e.decide("allowed.example"); d.Action != policy.Deny || d.RuleID != policy.RuleOrgInvalid {
		t.Errorf("decision %+v", d)
	}
}

// TestOrgPolicyApprovalsOff checks that nobody is asked while the
// organisation policy turns approvals off or fails closed.
func TestOrgPolicyApprovalsOff(t *testing.T) {
	b, st := testOrgBundle(false)
	e := newOrgTestEnv(t, b, st)
	var asked atomic.Int32
	next := browserFunc(func(context.Context, approvals.Request) (bool, string, error) {
		asked.Add(1)
		return true, approvals.ScopeSandbox, nil
	})
	confirm := func(string) sshagent.Confirmer {
		return sshagent.ConfirmFunc(func(context.Context, sshagent.SignRequest) (sshagent.Answer, error) {
			asked.Add(1)
			return sshagent.Answer{Allow: true}, nil
		})
	}
	ba, sc := e.op.browserApprover(next), e.op.signConfirmer(confirm)
	settings := e.op.settings(func() config.Settings {
		s := config.Defaults()
		s.Approvals.Enabled = true
		return s
	})
	ctx := context.Background()
	if !settings().Approvals.Enabled {
		t.Error("approvals on: the OAuth settings have approvals off")
	}
	if ok, scope, err := ba.AskBrowser(ctx, approvals.Request{Sandbox: "box"}); !ok || scope != approvals.ScopeSandbox || err != nil {
		t.Errorf("approvals on: %v %q %v", ok, scope, err)
	}
	if a, err := sc("box").ConfirmSign(ctx, sshagent.SignRequest{}); !a.Allow || err != nil {
		t.Errorf("approvals on: %+v %v", a, err)
	}
	if n := asked.Load(); n != 2 {
		t.Fatalf("asked %d times", n)
	}

	for _, tc := range []struct {
		name string
		b    *orgpolicy.Bundle
		st   orgpolicy.Status
	}{
		{"approvals off", func() *orgpolicy.Bundle { b, _ := testOrgBundle(true); return b }(), st},
		{"fail closed", nil, orgpolicy.Status{State: orgpolicy.StateInvalid, Error: "bad signature"}},
	} {
		e.w.set(tc.b, tc.st)
		e.op.Reload()
		asked.Store(0)
		if settings().Approvals.Enabled {
			t.Errorf("%s: the OAuth settings have approvals on", tc.name)
		}
		if ok, scope, err := ba.AskBrowser(ctx, approvals.Request{Sandbox: "box"}); ok || scope != approvals.ScopeOnce || err != nil {
			t.Errorf("%s: browser %v %q %v", tc.name, ok, scope, err)
		}
		if a, err := sc("box").ConfirmSign(ctx, sshagent.SignRequest{}); a.Allow || err != nil {
			t.Errorf("%s: signature %+v %v", tc.name, a, err)
		}
		if n := asked.Load(); n != 0 {
			t.Errorf("%s: asked %d times", tc.name, n)
		}
	}
	// With no next approver, each question is a deny.
	if ok, _, _ := e.op.browserApprover(nil).AskBrowser(ctx, approvals.Request{}); ok {
		t.Error("allow with no approver")
	}
}

// browserFunc is a function that satisfies oauth.BrowserApprover.
type browserFunc func(context.Context, approvals.Request) (bool, string, error)

func (f browserFunc) AskBrowser(ctx context.Context, req approvals.Request) (bool, string, error) {
	return f(ctx, req)
}

// TestOrgPolicyExpiresSoonAlert checks the alert of OnExpiresSoon.
func TestOrgPolicyExpiresSoonAlert(t *testing.T) {
	b, st := testOrgBundle(false)
	e := newOrgTestEnv(t, b, st)
	e.next()
	soon := st
	soon.Expires = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	e.w.opts.OnExpiresSoon(soon)
	_, al := wantEvents(t, e.next(), events.TypeAlert)
	if al.Kind != events.AlertOrgPolicy || !strings.Contains(al.Message, "acme expires on 2026-12-20T00:00:00Z") ||
		al.Details["expires"] != "2026-12-20T00:00:00Z" || al.Details["state"] != "active" {
		t.Errorf("alert %+v", al)
	}
	// The organisation policy stays active.
	if _, cst := e.op.Current(); cst.State != orgpolicy.StateActive {
		t.Errorf("state %s", cst.State)
	}
}

// testClock is a clock that a test moves.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// writeOrgBundle signs a document and writes a bundle to dir.
func writeOrgBundle(t *testing.T, dir string, serial int, issued, expires time.Time) {
	t.Helper()
	pub, sec, err := orgpolicy.Keygen("")
	if err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf("apiVersion: sandpit.dev/v1\nkind: OrgPolicy\nmetadata:\n  name: acme\n  serial: %d\n  issued: %s\n  expires: %s\nnetwork:\n  mode: open\n",
		serial, issued.UTC().Format(time.RFC3339), expires.UTC().Format(time.RFC3339))
	sig, err := orgpolicy.Sign(sec, "", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, orgpolicy.KeysDir), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{dir, filepath.Join(dir, orgpolicy.KeysDir)} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string][]byte{
		orgpolicy.PolicyFile:    []byte(doc),
		orgpolicy.SignatureFile: sig,
		filepath.Join(orgpolicy.KeysDir, "acme"+orgpolicy.KeySuffix): pub,
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p+".tmp", data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p+".tmp", 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			t.Fatal(err)
		}
	}
}

// needRootBundle skips a test that reads a real bundle when the test does
// not run as root, or when the temporary folder fails the owner check:
// the daemon reads only a bundle that root owns.
func needRootBundle(t *testing.T, dir string, now time.Time) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("the owner check of the organisation policy needs root")
	}
	if _, st := orgpolicy.Load(dir, now); st.State != orgpolicy.StateActive {
		if strings.Contains(st.Error, "belong") || strings.Contains(st.Error, "write to the folder") {
			t.Skipf("the temporary folder fails the owner check: %s", st.Error)
		}
		t.Fatalf("the test bundle is not valid: %+v", st)
	}
}

// TestOrgPolicyExpiryWithClock checks the expiry alert with the real
// watcher and a fake clock: at most one alert a day while the bundle
// expires in less than 7 days, then fail closed when it expires.
func TestOrgPolicyExpiryWithClock(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)}
	dir := filepath.Join(t.TempDir(), "org-policy")
	writeOrgBundle(t, dir, 1, clock.Now().Add(-time.Hour), clock.Now().Add(72*time.Hour))
	needRootBundle(t, dir, clock.Now())

	eng, err := policy.NewEngine(policy.Options{Path: filepath.Join(t.TempDir(), "policy.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(256)
	ch, cancel := bus.Subscribe(events.Filter{Types: []string{events.TypeOrgPolicy, events.TypeAlert}})
	defer cancel()
	e := &orgTestEnv{eng: eng, bus: bus, ch: ch}
	op := newOrgPolicy(orgOptions{Dir: dir, StateFile: filepath.Join(t.TempDir(), "org-policy.json"), Engine: eng, Bus: bus, Now: clock.Now, Interval: time.Hour})
	defer op.close()
	e.op = op
	ev, _ := wantEvents(t, e.next(), events.TypeOrgPolicy)
	if ev.State != "active" || ev.Name != "acme" {
		t.Fatalf("event %+v", ev)
	}

	// The first check gives the alert. A second check on the same day
	// does not.
	op.Reload()
	_, al := wantEvents(t, e.next(), events.TypeAlert)
	if al.Kind != events.AlertOrgPolicy || !strings.Contains(al.Message, "expires on 2026-12-17T09:00:00Z") {
		t.Errorf("alert %+v", al)
	}
	clock.add(2 * time.Hour)
	op.Reload()
	if evs := e.next(); len(evs) != 0 {
		t.Errorf("a second alert on the same day: %v", evs)
	}
	// Run also checks at its start, but on the same day it sends nothing.
	op.start()
	clock.add(23 * time.Hour)
	op.Reload()
	wantEvents(t, e.next(), events.TypeAlert)

	// After the end date, the daemon fails closed.
	clock.add(48 * time.Hour)
	op.Reload()
	ev, al = wantEvents(t, e.next(), events.TypeOrgPolicy, events.TypeAlert)
	if ev.State != "expired" || !strings.Contains(al.Message, "expired") {
		t.Errorf("event %+v, alert %+v", ev, al)
	}
	if o := eng.Org(); o == nil || o.State != policy.OrgExpired {
		t.Errorf("engine %+v", o)
	}
	if !op.Constraints().FailClosed() {
		t.Error("the manager limits do not fail closed")
	}
}

// TestOrgPolicyReloadReal checks Reload with the real watcher: a new bundle
// in the folder applies at once, with no wait for the next check.
func TestOrgPolicyReloadReal(t *testing.T) {
	now := time.Now()
	dir := filepath.Join(t.TempDir(), "org-policy")
	writeOrgBundle(t, dir, 1, now.Add(-time.Hour), now.AddDate(0, 1, 0))
	needRootBundle(t, dir, now)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	eng, err := policy.NewEngine(policy.Options{Path: filepath.Join(t.TempDir(), "policy.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	op := newOrgPolicy(orgOptions{Dir: dir, Engine: eng, Interval: time.Hour})
	defer op.close()
	if _, st := op.Current(); st.State != orgpolicy.StateNone || eng.Org() != nil {
		t.Fatalf("state %+v", st)
	}
	writeOrgBundle(t, dir, 2, now.Add(-time.Hour), now.AddDate(0, 1, 0))
	if _, st := op.Reload(); st.State != orgpolicy.StateActive || st.Serial != 2 {
		t.Fatalf("reload %+v", st)
	}
	if o := eng.Org(); o == nil || o.State != policy.OrgActive || o.Serial != 2 || o.Mode != policy.OrgModeOpen {
		t.Errorf("engine %+v", o)
	}
}

// TestOrgPolicySIGHUP checks that SIGHUP reads the organisation policy
// again, and that the API and the policy engine of the daemon show the
// new state.
func TestOrgPolicySIGHUP(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	w := useFakeOrgWatcher(t, nil, orgpolicy.Status{State: orgpolicy.StateNone, Dir: "/etc/sandpit/org-policy"})
	sigs := make(chan os.Signal, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Options{Paths: p, Signals: sigs}) }()
	deadline := time.Now().Add(30 * time.Second)
	for !healthy(p.Socket()) {
		select {
		case err := <-done:
			t.Fatalf("the daemon stopped at start: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the daemon does not answer")
		}
		time.Sleep(20 * time.Millisecond)
	}
	c := unixClient(p.Socket())
	orgState := func(method, path string) map[string]any {
		t.Helper()
		req, err := http.NewRequest(method, "http://sandpitd"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, err)
		}
		return out
	}
	if s := orgState("GET", "/v1/policy/org"); s["state"] != "none" {
		t.Fatalf("policy %v", s)
	}
	if n := w.runs.Load(); n != 1 {
		t.Errorf("the watcher runs %d times", n)
	}

	b, st := testOrgBundle(false)
	w.set(b, st)
	sigs <- syscall.SIGHUP
	for {
		s := orgState("GET", "/v1/policy/org")
		log, _ := os.ReadFile(p.DaemonLog())
		if s["state"] == "active" && strings.Contains(string(log), "organisation policy reloaded") {
			if s["name"] != "acme" {
				t.Errorf("policy %v", s)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reload: %v\n%s", s, log)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if w.reloadCount() < 1 {
		t.Error("no reload of the watcher")
	}

	// A bundle that is not valid: the API reload shows it, and the policy
	// check of the daemon denies all traffic.
	w.set(nil, orgpolicy.Status{State: orgpolicy.StateInvalid, Dir: "/etc/sandpit/org-policy", Error: "the signature is not valid"})
	if s := orgState("POST", "/v1/policy/org/reload"); s["state"] != "invalid" || s["error"] != "the signature is not valid" {
		t.Errorf("reload %v", s)
	}
	resp, err := c.Post("http://sandpitd/v1/policy/check", "application/json", strings.NewReader(`{"host":"example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	var check struct {
		Decision string `json:"decision"`
		RuleID   string `json:"rule_id"`
		Org      bool   `json:"org"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&check)
	resp.Body.Close()
	if check.Decision != "deny" || check.RuleID != policy.RuleOrgInvalid || !check.Org {
		t.Errorf("check %+v", check)
	}
	if s := orgState("GET", "/v1/system/info"); fmt.Sprint(s["org_policy"]) != "map[state:invalid]" {
		t.Errorf("system info org_policy %v", s["org_policy"])
	}

	sigs <- syscall.SIGTERM
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no stop on SIGTERM")
	}
	// close stopped the watcher.
	if n := w.runs.Load(); n != 1 {
		t.Errorf("the watcher ran %d times", n)
	}
}
