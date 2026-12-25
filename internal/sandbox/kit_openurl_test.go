package sandbox

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// hostOpens records the URLs that kitHostOpen gets in a test.
type hostOpens struct {
	mu   sync.Mutex
	urls []string
	// fail, when it is not nil, is the error of each open.
	fail error
}

func (h *hostOpens) list() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.urls)
}

// withHostOpener replaces kitHostOpenerAvailable and kitHostOpen for the
// test. available tells if a program of the host can open a URL.
func withHostOpener(t *testing.T, available bool) *hostOpens {
	t.Helper()
	h := &hostOpens{}
	oldAvail, oldOpen := kitHostOpenerAvailable, kitHostOpen
	kitHostOpenerAvailable = func(*manager) bool { return available }
	kitHostOpen = func(_ context.Context, _ *manager, u *url.URL) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.fail != nil {
			return h.fail
		}
		h.urls = append(h.urls, u.String())
		return nil
	}
	t.Cleanup(func() { kitHostOpenerAvailable, kitHostOpen = oldAvail, oldOpen })
	return h
}

// openURLKit writes a kit with open-url@1 and hooks that declare BROWSER,
// and grants it.
func openURLKit(te *testEnv, optional bool) string {
	te.t.Helper()
	ref := writeRuntimeKitLayout(te.t, nil, kitCap(te.t, "open-url@1", optional), lifecycleCap(te.t, spec.Lifecycle{
		Install: []spec.InstallHook{{Command: spec.CommandLine{"/bin/true"}, Env: []string{"BROWSER"}}},
		Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/true"}, Env: []string{"BROWSER", "OTHER"}}},
	}))
	grantKit(te, ref)
	return ref
}

// startOpenURLBox makes and starts a kit sandbox whose guest serves the
// kit operations and the BROWSER socket, and can make the helper.
func startOpenURLBox(te *testEnv, name, ref string, opts *KitOptions) (*Sandbox, *fakeBrowser) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: opts})
	g := te.setKitGuest(sb.ID, nil)
	g.mu.Lock()
	g.features = append(g.features, guestproto.FeatureBrowser, guestproto.FeatureKitOpenURL)
	g.mu.Unlock()
	te.mustOp(te.m.Start(bg, name))
	return te.get(name), g.browser
}

// sendURL sends one URL through the BROWSER socket of the fake guest, and
// returns the answer of the daemon.
func sendURL(t *testing.T, fb *fakeBrowser, raw string) guestproto.BrowserResult {
	t.Helper()
	eventually(t, "an accept call waits", func() bool { return fb.waiting.Load() >= 1 })
	fb.frames <- browserFrame(t, guestproto.BrowserOpen{URL: raw, PID: 7, Command: "xdg-open", User: "agent"})
	a := fb.answer(t)
	if a.err != nil {
		t.Fatalf("answer for a URL: %v", a.err)
	}
	return a.res
}

func TestKitOpenURLTypesClaimed(t *testing.T) {
	for _, typ := range []string{spec.CapabilityOpenURL, spec.CapabilityAutoRestart} {
		if hs := kitHandlersFor(map[string]bool{typ: true}); len(hs) != 1 {
			t.Errorf("%d handlers claim %s, want 1", len(hs), typ)
		}
	}
}

// TestKitOpenURLIsolated checks the guest config, and the URLs of a
// sandbox with open_url_isolated: valid URLs are accepted and open
// nothing, other URLs are refused with a reason, and each URL counts in
// the budget. The OAuth hooks never see a URL.
func TestKitOpenURLIsolated(t *testing.T) {
	opener := withHostOpener(t, false)
	hooks := newBrowserHooks()
	te := newTestEnv(t, withKitGrants, withBrowserHooks(hooks))
	ref := openURLKit(te, false)
	sb, fb := startOpenURLBox(te, "iso", ref, &KitOptions{OpenURLIsolated: true, OpenURLBudget: 6})

	sp := te.drv.spec(sb.ID)
	kc := sp.Guest.Kit
	if !sp.Guest.Browser || kc == nil || kc.OpenURL == nil || !kc.OpenURL.Isolated || kc.OpenURL.Budget != 6 {
		t.Fatalf("guest config: browser %v, kit %+v", sp.Guest.Browser, kc)
	}
	if got := kc.RuntimeEnv["BROWSER"]; got != guestproto.KitOpenURLHelper {
		t.Errorf("BROWSER of the workload %q", got)
	}
	if v, ok := envOf(kc.Install[0].Env, "BROWSER"); !ok || v != guestproto.KitOpenURLHelper {
		t.Errorf("install hook env %q", kc.Install[0].Env)
	}
	if v, ok := envOf(kc.Startup[0].Env, "BROWSER"); !ok || v != guestproto.KitOpenURLHelper {
		t.Errorf("startup hook env %q", kc.Startup[0].Env)
	}
	if _, ok := envOf(kc.Startup[0].Env, "OTHER"); ok {
		t.Errorf("startup hook env has a variable that the host does not have: %q", kc.Startup[0].Env)
	}

	for _, u := range []string{"http://example.invalid/accepted", "https://example.invalid/accepted"} {
		if res := sendURL(t, fb, u); !res.Opened || res.Message != msgKitURLIsolated {
			t.Errorf("%s: %+v", u, res)
		}
	}
	bad := map[string]string{
		"file:///etc/passwd":                     "scheme",
		"https://user:password@example.invalid/": "user name",
		"https://example.invalid/a b":            "white space",
		`https://example.invalid/\x`:             "backslash",
	}
	for u, reason := range bad {
		res := sendURL(t, fb, u)
		if res.Opened || !strings.HasPrefix(res.Message, msgKitURLBad) || !strings.Contains(res.Message, reason) {
			t.Errorf("%q: %+v", u, res)
		}
		if strings.Contains(res.Message, "example.invalid") || strings.Contains(res.Message, "passwd") {
			t.Errorf("%q: the answer quotes the URL: %q", u, res.Message)
		}
	}
	// Six URLs used the budget of six.
	if res := sendURL(t, fb, "https://example.invalid/accepted"); res.Opened || res.Message != msgKitURLRate {
		t.Errorf("a URL over the budget: %+v", res)
	}
	if n := len(hooks.requests()); n != 0 {
		t.Errorf("the OAuth hooks got %d URLs", n)
	}
	if got := opener.list(); len(got) != 0 {
		t.Errorf("isolated URLs opened on the host: %q", got)
	}
}

// TestKitOpenURLHost checks the URLs that go to the host opener, and the
// policy checks.
func TestKitOpenURLHost(t *testing.T) {
	opener := withHostOpener(t, true)
	te := newTestEnv(t, withKitGrants)
	ref := openURLKit(te, false)
	sb, fb := startOpenURLBox(te, "host", ref, &KitOptions{OpenURLBudget: 20})
	if kc := te.drv.spec(sb.ID).Guest.Kit; kc.OpenURL == nil || kc.OpenURL.Isolated || kc.OpenURL.Budget != 20 {
		t.Fatalf("open-url config %+v", kc.OpenURL)
	}

	if res := sendURL(t, fb, "HTTPS://Example.COM/device?code=ABCD#x"); !res.Opened || res.Message != "" {
		t.Fatalf("answer %+v", res)
	}
	if res := sendURL(t, fb, "http://localhost:3000/cb"); !res.Opened {
		t.Fatalf("answer %+v", res)
	}
	if got := opener.list(); !slices.Equal(got, []string{"https://example.com/device?code=ABCD#x", "http://localhost:3000/cb"}) {
		t.Errorf("host opens %q", got)
	}

	// A host name of the sandbox network, and a host that an explicit
	// deny rule denies, are refused. A preset default does not count.
	if res := sendURL(t, fb, "https://gateway.sandpit.internal/x"); res.Opened || res.Message != msgKitURLInternal {
		t.Errorf("internal host: %+v", res)
	}
	if _, err := te.pol.AddRule(policy.Rule{Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"blocked.example"}, Sandbox: sb.Name}); err != nil {
		t.Fatal(err)
	}
	if res := sendURL(t, fb, "https://blocked.example/login"); res.Opened || res.Message != msgKitURLPolicy {
		t.Errorf("denied host: %+v", res)
	}
	if res := sendURL(t, fb, "https://not-allowed.example/login"); !res.Opened {
		t.Errorf("a host with no rule: %+v", res)
	}

	// An opener that fails gives a plain answer.
	opener.mu.Lock()
	opener.fail = errors.New("the program xdg-open failed")
	opener.mu.Unlock()
	if res := sendURL(t, fb, "https://example.com/again"); res.Opened || res.Message != msgKitURLNoOpener {
		t.Errorf("failed open: %+v", res)
	}
	if n := len(opener.list()); n != 3 {
		t.Errorf("%d host opens", n)
	}
}

// TestKitOpenURLBudget checks the default budget of a sandbox.
func TestKitOpenURLBudget(t *testing.T) {
	withHostOpener(t, false)
	te := newTestEnv(t, withKitGrants)
	ref := openURLKit(te, false)
	_, fb := startOpenURLBox(te, "budget", ref, &KitOptions{OpenURLIsolated: true})
	for i := range kitOpenURLBurst {
		if res := sendURL(t, fb, "https://example.invalid/"); !res.Opened {
			t.Fatalf("URL %d: %+v", i, res)
		}
	}
	if res := sendURL(t, fb, "https://example.invalid/"); res.Opened || res.Message != msgKitURLRate {
		t.Errorf("a URL over the default budget: %+v", res)
	}
}

// TestKitOpenURLStop checks that a stop ends the state of the boot, and
// that a new start makes a new state.
func TestKitOpenURLStop(t *testing.T) {
	withHostOpener(t, false)
	te := newTestEnv(t, withKitGrants)
	ref := openURLKit(te, false)
	sb, _ := startOpenURLBox(te, "stop", ref, &KitOptions{OpenURLIsolated: true})
	te.mi.mu.Lock()
	rt := te.mi.byID[sb.ID].rt
	te.mi.mu.Unlock()
	if rt == nil || rt.openURL == nil || !rt.openURL.active() {
		t.Fatal("the runtime has no open-url state")
	}
	first := rt.openURL

	te.mustOp(te.m.Stop(bg, "stop", time.Second))
	if first.active() || kitOpenURLFor(sb.ID) != nil || kitOpenURLGuest(sb.ID) {
		t.Fatal("the state stays after the stop")
	}
	res := rt.serveKitOpenURL(bg, first, oauth.BrowserRequest{Sandbox: "stop", URL: "https://example.invalid/"})
	if res.Opened || res.Message != msgKitURLEnded {
		t.Errorf("a URL after the stop: %+v", res)
	}

	te.mustOp(te.m.Start(bg, "stop"))
	second := kitOpenURLFor(sb.ID)
	if second == nil || second == first || !second.active() {
		t.Fatal("no new state after the start")
	}
	te.mustOp(te.m.Remove(bg, "stop", true))
	if second.active() || kitOpenURLFor(sb.ID) != nil {
		t.Error("the state stays after the remove")
	}
}

// TestKitOpenURLUnavailable checks a host with no program that opens a
// URL: a required request stops the create, unless the URLs are isolated,
// and an optional request is skipped.
func TestKitOpenURLUnavailable(t *testing.T) {
	withHostOpener(t, false)
	te := newTestEnv(t, withKitGrants)
	required := openURLKit(te, false)
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "req", Kits: []kits.RefArgs{{Ref: required}}})),
		CodeInvalid, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "open-url@1") || !strings.Contains(e.Message, "no program") {
		t.Errorf("message %q", e.Message)
	}
	if !strings.Contains(e.Hint, "--reject-capability open-url@1") {
		t.Errorf("hint %q", e.Hint)
	}
	te.create(CreateRequest{Agent: "shell", Name: "iso", Kits: []kits.RefArgs{{Ref: required}}, KitOptions: &KitOptions{OpenURLIsolated: true}})

	optional := openURLKit(te, true)
	sb, _, kc := startKitBox(te, "opt", optional)
	if kc.OpenURL != nil || kc.RuntimeEnv["BROWSER"] != "" || te.drv.spec(sb.ID).Guest.Browser {
		t.Errorf("a skipped request: open-url %+v, env %v", kc.OpenURL, kc.RuntimeEnv)
	}
	if !kitSkipped(te, "opt", "open-url@1") {
		t.Error("the kit state does not record the skip")
	}
}

// TestKitOpenURLOrg checks the organisation switch of the browser shim at
// a create, at a start and for a URL of a running sandbox.
func TestKitOpenURLOrg(t *testing.T) {
	withHostOpener(t, true)
	var org orgLimits
	te := newTestEnv(t, withKitGrants, withOrg(&org))
	ref := openURLKit(te, false)
	sb, fb := startOpenURLBox(te, "run", ref, nil)
	before := te.create(CreateRequest{Agent: "shell", Name: "before", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(before.ID, nil)

	org.set(&orgpolicy.Constraints{BrowserShim: orgpolicy.SwitchOff})
	if res := sendURL(t, fb, "https://example.com/"); res.Opened || res.Message != msgKitURLOrgOff {
		t.Errorf("a URL with the shim off: %+v", res)
	}
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "after", Kits: []kits.RefArgs{{Ref: ref}}})),
		CodeInvalid, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "organisation policy") {
		t.Errorf("create error %q", e.Message)
	}
	op, err := te.m.Start(bg, "before")
	te.wantOpFailed(op, err, CodeForbidden, ReasonOrgLocked)
	if sb := te.get(sb.ID); sb.State != StateRunning {
		t.Errorf("the running sandbox is %s", sb.State)
	}
}

// TestKitOpenURLOldGuest checks that a guest agent with no helper stops
// the start.
func TestKitOpenURLOldGuest(t *testing.T) {
	withHostOpener(t, true)
	te := newTestEnv(t, withKitGrants)
	ref := openURLKit(te, false)
	sb := te.create(CreateRequest{Agent: "shell", Name: "old", Kits: []kits.RefArgs{{Ref: ref}}})
	g := te.setKitGuest(sb.ID, nil)
	g.mu.Lock()
	g.features = append(g.features, guestproto.FeatureBrowser)
	g.mu.Unlock()
	op, err := te.m.Start(bg, "old")
	xerr := te.wantOpFailed(op, err, CodeUnavailable, "")
	if !strings.Contains(xerr.Message, "open-url@1") {
		t.Errorf("message %q", xerr.Message)
	}
	if kitOpenURLFor(sb.ID) != nil {
		t.Error("the state stays after a failed start")
	}
}

func TestKitURLLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	l := newKitURLLimiter(2, clock)
	// allowed asks for 5 URLs and returns how many the limiter allows.
	allowed := func() int {
		n := 0
		for range 5 {
			if l.allow() {
				n++
			}
		}
		return n
	}
	if n := allowed(); n != 2 {
		t.Fatalf("a full limiter of 2 allows %d URLs", n)
	}
	now = now.Add(kitOpenURLRefill)
	if n := allowed(); n != 1 {
		t.Fatalf("%d URLs after one refill time, want 1", n)
	}
	now = now.Add(time.Hour)
	if n := allowed(); n != 2 {
		t.Fatalf("a limiter of 2 allows %d URLs after an hour", n)
	}
	// A clock that goes back adds nothing.
	now = now.Add(-time.Hour)
	if l.allow() {
		t.Fatal("a clock that goes back added a URL")
	}
	if d := newKitURLLimiter(0, clock); d.burst != kitOpenURLBurst {
		t.Errorf("default size %v", d.burst)
	}
}

// TestKitOpenURLPolicyPorts checks the port of the policy request.
func TestKitOpenURLPolicyPorts(t *testing.T) {
	te := newTestEnv(t)
	if _, err := te.pol.AddRule(policy.Rule{Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"svc.example:8443", "10.1.2.3"}}); err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]string{
		"https://svc.example:8443/":     msgKitURLPolicy,
		"https://svc.example/":          "",
		"http://10.1.2.3/":              msgKitURLPolicy,
		"http://SANDPIT.INTERNAL./":     msgKitURLInternal,
		"https://x.y.sandpit.internal/": msgKitURLInternal,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := te.mi.kitOpenURLPolicy(bg, "box", u); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}
