package policy

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// kitUserPolicy is the local policy of the kit tests. It uses the
// allow-all preset, which must not apply to a sandbox with kit rules.
const kitUserPolicy = `default: allow-all
rules:
  - deny: network
    hosts: ["blocked-by-user.example.org"]
    sandbox: kit-box
    id: user-deny
  - allow: network
    hosts: ["extra.example.net", "evil.example.net"]
    sandbox: kit-box
    id: user-allow
  - allow: network
    hosts: ["bounded-user.example.com"]
    sandbox: kit-box
    id: user-bounded
  - allow: http
    hosts: ["narrowed.example.org"]
    methods: [GET]
    sandbox: kit-box
    id: user-narrow
  - allow: network
    hosts: ["10.2.3.4:5432"]
    sandbox: kit-box
    id: user-ip
`

const kitBox = "kit-box"

// kitInstallRules are the kit rules of the install phase of the tests.
func kitInstallRules() []Rule {
	return []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"dl.example.com", "*.pkg.example.com"}},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"bad.pkg.example.com"}},
	}
}

// kitRuntimeRules are the kit rules of the runtime phase of the tests.
func kitRuntimeRules() []Rule {
	return []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"**.example.org", "evil.example.net", "api.open.example"}},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"bad.example.org", "dl.example.com", "9.9.0.0/16"}},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"evil.example.net"}},
		// A bounded entry: network-policy@2 with methods and paths.
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.bounded.example", "bounded-user.example.com"}},
		{Action: Allow, Kind: KindHTTP, Hosts: []string{"api.bounded.example", "bounded-user.example.com"}, Methods: []string{"GET"}, Paths: []string{"/v1/**"}},
		// An unbounded entry for one port of the bounded host.
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.bounded.example:22"}},
		// A bounded deny entry.
		{Action: Deny, Kind: KindHTTP, Hosts: []string{"api.open.example", "ask.example.net"}, Methods: []string{"DELETE"}},
		// A kit rule cannot open a private address or host services.
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"host.sandpit.internal:8080", "10.9.9.9"}},
	}
}

// newKitEngine returns an engine with kitUserPolicy, the template rules
// and the kit rules of kit-box, in the install phase.
func newKitEngine(t *testing.T, opts Options) *Engine {
	t.Helper()
	e := newTestEngine(t, kitUserPolicy, opts)
	if err := e.SetTemplateRules(kitBox, []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.agent.example:443"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.SetKitRules(kitBox, kitInstallRules(), kitRuntimeRules()); err != nil {
		t.Fatalf("SetKitRules: %v", err)
	}
	return e
}

func setKitPhase(t *testing.T, e *Engine, p KitPhase) {
	t.Helper()
	if err := e.SetKitPhase(kitBox, p); err != nil {
		t.Fatalf("SetKitPhase(%s): %v", p, err)
	}
}

// kitRuleID returns the ID of the kit rule of the phase whose first host
// is host, with the kind and the action.
func kitRuleID(t *testing.T, rules []Rule, host string, a Action, k Kind) string {
	t.Helper()
	for _, r := range rules {
		if r.Source == SourceKit && r.Action == a && r.Kind == k && r.Hosts[0] == host {
			return r.ID
		}
	}
	t.Fatalf("no kit rule %s %s %s in %+v", a, k, host, rules)
	return ""
}

func kitConn(host string, port uint16) Request {
	return Request{Sandbox: kitBox, Host: host, Port: port}
}

func kitHTTP(host string, port uint16, method, path string) Request {
	return Request{Sandbox: kitBox, Host: host, Port: port, Method: method, Path: path, Phase: PhaseHTTP}
}

// TestKitPhaseMatrix checks the decision order for a sandbox with kit
// rules in each phase: deny wins inside a phase, a deny rule of the
// runtime phase does not apply during the install, and the denies of the
// user and of the organisation win.
func TestKitPhaseMatrix(t *testing.T) {
	ctx := context.Background()
	e := newKitEngine(t, Options{})
	if got := e.KitPhaseOf(kitBox); got != KitPhaseInstall {
		t.Fatalf("phase after SetKitRules: %s", got)
	}
	install := e.Rules(kitBox, true)
	setKitPhase(t, e, KitPhaseRuntime)
	runtime := e.Rules(kitBox, true)
	setKitPhase(t, e, KitPhaseInstall)

	dlAllow := kitRuleID(t, install, "dl.example.com", Allow, KindNetwork)
	pkgDeny := kitRuleID(t, install, "bad.pkg.example.com", Deny, KindNetwork)
	orgAllow := kitRuleID(t, runtime, "**.example.org", Allow, KindNetwork)
	orgDeny := kitRuleID(t, runtime, "bad.example.org", Deny, KindNetwork)
	evilDeny := kitRuleID(t, runtime, "evil.example.net", Deny, KindNetwork)

	type want struct {
		action Action
		rule   string
	}
	cases := []struct {
		name    string
		req     Request
		install want
		runtime want
	}{
		{"install allow", kitConn("dl.example.com", 443), want{Allow, dlAllow}, want{Deny, orgDeny}},
		{"install wildcard", kitConn("a.pkg.example.com", 443), want{Allow, dlAllow}, want{Deny, RuleKitDefaultDeny}},
		{"install deny wins", kitConn("bad.pkg.example.com", 443), want{Deny, pkgDeny}, want{Deny, RuleKitDefaultDeny}},
		{"runtime allow", kitConn("www.example.org", 443), want{Deny, RuleKitDefaultDeny}, want{Allow, orgAllow}},
		{"runtime deny wins", kitConn("bad.example.org", 443), want{Deny, RuleKitDefaultDeny}, want{Deny, orgDeny}},
		{"user deny wins over kit allow", kitConn("blocked-by-user.example.org", 443), want{Deny, "user-deny"}, want{Deny, "user-deny"}},
		{"kit deny wins over user allow", kitConn("evil.example.net", 443), want{Allow, "user-allow"}, want{Deny, evilDeny}},
		{"user allow wins over kit default", kitConn("extra.example.net", 443), want{Allow, "user-allow"}, want{Allow, "user-allow"}},
		{"template allow", kitConn("api.agent.example", 443), want{Allow, "t-"}, want{Allow, "t-"}},
		{"no preset", kitConn("api.anthropic.com", 443), want{Deny, RuleKitDefaultDeny}, want{Deny, RuleKitDefaultDeny}},
		{"kit IP deny", Request{Sandbox: kitBox, IP: netip.MustParseAddr("9.9.1.1"), Port: 443}, want{Deny, RuleKitDefaultDeny}, want{Deny, orgDeny}},
		{"private address", Request{Sandbox: kitBox, Host: "10.9.9.9", Port: 443}, want{Deny, RulePrivateAddress}, want{Deny, RulePrivateAddress}},
		{"user IP rule opens a private address", Request{Sandbox: kitBox, Host: "10.2.3.4", Port: 5432}, want{Allow, "user-ip"}, want{Allow, "user-ip"}},
		{"host services", kitConn("host.sandpit.internal", 8080), want{Deny, RuleHostServices}, want{Deny, RuleHostServices}},
		{"other sandbox uses the preset", Request{Sandbox: "other-box", Host: "dl.example.com", Port: 443}, want{Allow, RulePresetAllowAll}, want{Allow, RulePresetAllowAll}},
	}
	for _, phase := range []KitPhase{KitPhaseInstall, KitPhaseRuntime} {
		setKitPhase(t, e, phase)
		for _, c := range cases {
			w := c.install
			if phase == KitPhaseRuntime {
				w = c.runtime
			}
			d := e.Decide(ctx, c.req)
			if d.Action != w.action || !strings.HasPrefix(d.RuleID, w.rule) {
				t.Errorf("%s, %s phase: %s %s (%s), want %s %s", c.name, phase, d.Action, d.RuleID, d.Reason, w.action, w.rule)
			}
			if d.RuleID == RuleKitDefaultDeny && d.Explicit {
				t.Errorf("%s, %s phase: the default deny of the kits is explicit", c.name, phase)
			}
			if d.Rule != nil && d.Rule.Source == SourceKit && (d.Rule.KitPhase != phase || d.Rule.Sandbox != kitBox) {
				t.Errorf("%s, %s phase: decision by the kit rule %+v", c.name, phase, d.Rule)
			}
		}
	}
}

// TestKitOrgLayer checks that the kit rules cannot widen the organisation
// policy.
func TestKitOrgLayer(t *testing.T) {
	ctx := context.Background()
	e := newKitEngine(t, Options{})
	setKitPhase(t, e, KitPhaseRuntime)
	org := &Org{State: OrgActive, Name: "acme", Mode: OrgModeOpen, Rules: []Rule{
		{ID: "no-org", Action: Deny, Kind: KindNetwork, Hosts: []string{"locked.example.org"}},
	}}
	if err := e.SetOrg(org); err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(ctx, kitConn("locked.example.org", 443)); d.Action != Deny || d.RuleID != "org-no-org" || !d.FromOrg() {
		t.Errorf("organisation deny: %+v", d)
	}
	if d := e.Decide(ctx, kitConn("www.example.org", 443)); d.Action != Allow || !strings.HasPrefix(d.RuleID, "k-") {
		t.Errorf("open mode, kit allow: %+v", d)
	}

	org.Mode = OrgModeClosed
	org.Rules = append(org.Rules, Rule{ID: "corp", Action: Allow, Kind: KindNetwork, Hosts: []string{"www.example.org", "corp.example.com"}})
	if err := e.SetOrg(org); err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(ctx, kitConn("www.example.org", 443)); d.Action != Allow || !strings.HasPrefix(d.RuleID, "k-") {
		t.Errorf("closed mode, kit and organisation allow: %+v", d)
	}
	if d := e.Decide(ctx, kitConn("api.example.org", 443)); d.Action != Deny || d.RuleID != RuleOrgNotAllowed {
		t.Errorf("closed mode, kit allow only: %+v", d)
	}
	// The organisation allow rule counts with the local allow rules.
	if d := e.Decide(ctx, kitConn("corp.example.com", 443)); d.Action != Allow || d.RuleID != "org-corp" {
		t.Errorf("closed mode, organisation allow: %+v", d)
	}
	if d := e.Decide(ctx, kitConn("other.example.com", 443)); d.Action != Deny || d.RuleID != RuleOrgNotAllowed {
		t.Errorf("closed mode, default: %+v", d)
	}
	if err := e.SetOrg(&Org{State: OrgInvalid}); err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(ctx, kitConn("www.example.org", 443)); d.Action != Deny || d.RuleID != RuleOrgInvalid {
		t.Errorf("invalid organisation policy: %+v", d)
	}
	if e.DNSAllowed(kitBox, "www.example.org") {
		t.Error("DNSAllowed with an invalid organisation policy")
	}
}

// TestKitApprovals checks that the user is asked only in the runtime phase.
func TestKitApprovals(t *testing.T) {
	ctx := context.Background()
	var on atomic.Bool
	on.Store(true)
	e := newKitEngine(t, Options{Approvals: on.Load})
	d := e.Decide(ctx, kitConn("unknown.example.net", 443))
	if d.Action != Deny || d.RuleID != RuleKitDefaultDeny || !strings.Contains(d.Reason, "install phase") {
		t.Errorf("install phase with approvals: %+v", d)
	}
	if e.DNSAllowed(kitBox, "unknown.example.net") {
		t.Error("DNSAllowed in the install phase for a name that no rule allows")
	}
	setKitPhase(t, e, KitPhaseRuntime)
	d = e.Decide(ctx, kitConn("unknown.example.net", 443))
	if d.Action != Ask || d.RuleID != RuleKitDefaultDeny || d.Explicit || d.HTTPRules {
		t.Errorf("runtime phase with approvals: %+v", d)
	}
	if !e.DNSAllowed(kitBox, "unknown.example.net") {
		t.Error("DNSAllowed in the runtime phase with approvals")
	}
	// An ask for a host with a kit HTTP deny rule needs the HTTP rules.
	d = e.Decide(ctx, kitConn("ask.example.net", 443))
	if d.Action != Ask || d.RuleID != RuleKitDefaultDeny || !d.HTTPRules {
		t.Errorf("ask with a kit HTTP deny rule: %+v", d)
	}
	if d := e.Decide(ctx, kitHTTP("ask.example.net", 443, "DELETE", "/x")); d.Action != Deny || d.Rule == nil || d.Rule.Source != SourceKit {
		t.Errorf("ask host, DELETE: %+v", d)
	}
	on.Store(false)
	if d := e.Decide(ctx, kitConn("unknown.example.net", 443)); d.Action != Deny || d.RuleID != RuleKitDefaultDeny {
		t.Errorf("runtime phase without approvals: %+v", d)
	}
	// The organisation policy can turn approvals off.
	on.Store(true)
	if err := e.SetOrg(&Org{State: OrgActive, Name: "acme", Mode: OrgModeOpen, Approvals: OrgApprovalsOff}); err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(ctx, kitConn("unknown.example.net", 443)); d.Action != Deny || d.RuleID != RuleKitDefaultDeny {
		t.Errorf("approvals off by the organisation: %+v", d)
	}
}

// TestKitBounded checks the network-policy@2 entries with methods or
// paths: a bounded host allows only the HTTP requests of its HTTP rules.
func TestKitBounded(t *testing.T) {
	ctx := context.Background()
	e := newKitEngine(t, Options{})
	setKitPhase(t, e, KitPhaseRuntime)
	rules := e.Rules(kitBox, false)
	netRule := kitRuleID(t, rules, "api.bounded.example", Allow, KindNetwork)
	httpRule := kitRuleID(t, rules, "api.bounded.example", Allow, KindHTTP)
	portRule := kitRuleID(t, rules, "api.bounded.example:22", Allow, KindNetwork)
	deleteRule := kitRuleID(t, rules, "api.open.example", Deny, KindHTTP)

	d := e.Decide(ctx, kitConn("api.bounded.example", 443))
	if d.Action != Allow || d.RuleID != netRule || !d.HTTPRules {
		t.Errorf("bounded connection: %+v", d)
	}
	if !e.KitHTTPOnly(kitBox, "api.bounded.example", 443) || !e.Intercept(kitBox, "api.bounded.example", 443) {
		t.Error("a bounded host is not HTTP only, or needs no interception")
	}
	if d := e.Decide(ctx, kitHTTP("api.bounded.example", 443, "GET", "/v1/models")); d.Action != Allow || d.RuleID != httpRule || !d.HTTPRules {
		t.Errorf("allowed request: %+v", d)
	}
	for _, r := range []Request{
		kitHTTP("api.bounded.example", 443, "POST", "/v1/models"),
		kitHTTP("api.bounded.example", 443, "GET", "/v2/models"),
		kitHTTP("api.bounded.example", 443, "GET", "/v1/../admin"),
	} {
		if d := e.Decide(ctx, r); d.Action != Deny || d.RuleID != RuleHTTPNarrowed || !strings.Contains(d.Reason, "of the kits") {
			t.Errorf("%s %s: %+v", r.Method, r.Path, d)
		}
	}

	// An unbounded entry for port 22 opens that port for all traffic.
	d = e.Decide(ctx, kitConn("api.bounded.example", 22))
	if d.Action != Allow || d.RuleID != portRule || d.HTTPRules {
		t.Errorf("port 22: %+v", d)
	}
	if e.KitHTTPOnly(kitBox, "api.bounded.example", 22) || e.Intercept(kitBox, "api.bounded.example", 22) {
		t.Error("port 22 is HTTP only")
	}
	if d := e.Decide(ctx, kitHTTP("api.bounded.example", 22, "POST", "/x")); d.Action != Allow || d.RuleID != portRule {
		t.Errorf("port 22, HTTP request: %+v", d)
	}

	// A local allow rule opens a bounded host for all traffic.
	d = e.Decide(ctx, kitConn("bounded-user.example.com", 443))
	if d.Action != Allow || d.RuleID != "user-bounded" || d.HTTPRules {
		t.Errorf("bounded host with a user allow: %+v", d)
	}
	if e.KitHTTPOnly(kitBox, "bounded-user.example.com", 443) {
		t.Error("a bounded host with a user allow is HTTP only")
	}
	if d := e.Decide(ctx, kitHTTP("bounded-user.example.com", 443, "POST", "/x")); d.Action != Allow || d.RuleID != "user-bounded" {
		t.Errorf("bounded host with a user allow, POST: %+v", d)
	}

	// A bounded deny entry needs the HTTP rules on an open host.
	d = e.Decide(ctx, kitConn("api.open.example", 443))
	if d.Action != Allow || !d.HTTPRules || e.KitHTTPOnly(kitBox, "api.open.example", 443) || !e.Intercept(kitBox, "api.open.example", 443) {
		t.Errorf("open host with an HTTP deny: %+v", d)
	}
	if d := e.Decide(ctx, kitHTTP("api.open.example", 443, "DELETE", "/x")); d.Action != Deny || d.RuleID != deleteRule {
		t.Errorf("DELETE: %+v", d)
	}
	if d := e.Decide(ctx, kitHTTP("api.open.example", 443, "GET", "/x")); d.Action != Allow {
		t.Errorf("GET: %+v", d)
	}

	// The local HTTP rules narrow a kit allow.
	if d := e.Decide(ctx, kitHTTP("narrowed.example.org", 443, "POST", "/x")); d.Action != Deny || d.RuleID != RuleHTTPNarrowed {
		t.Errorf("user HTTP rule on a kit allow, POST: %+v", d)
	}
	if d := e.Decide(ctx, kitHTTP("narrowed.example.org", 443, "GET", "/x")); d.Action != Allow || d.RuleID != "user-narrow" {
		t.Errorf("user HTTP rule on a kit allow, GET: %+v", d)
	}

	// In the install phase, the runtime rules do not apply.
	setKitPhase(t, e, KitPhaseInstall)
	if e.KitHTTPOnly(kitBox, "api.bounded.example", 443) || e.Intercept(kitBox, "api.open.example", 443) {
		t.Error("the runtime rules apply in the install phase")
	}
	if e.KitHTTPOnly("other-box", "api.bounded.example", 443) {
		t.Error("KitHTTPOnly for a sandbox with no kit rules")
	}
}

// TestKitAddressesAndDNS checks DeniedAddr, DecideAddrs and DNSAllowed for
// a sandbox with kit rules.
func TestKitAddressesAndDNS(t *testing.T) {
	ctx := context.Background()
	e := newKitEngine(t, Options{})
	a := netip.MustParseAddr("9.9.4.4")
	if r := e.DeniedAddr(kitBox, a, 443); r != nil {
		t.Errorf("install phase: %s denied by %s", a, r.ID)
	}
	setKitPhase(t, e, KitPhaseRuntime)
	r := e.DeniedAddr(kitBox, a, 443)
	if r == nil || r.Source != SourceKit {
		t.Fatalf("runtime phase: DeniedAddr %+v", r)
	}
	if r := e.DeniedAddr("other-box", a, 443); r != nil {
		t.Errorf("other sandbox: %s denied by %s", a, r.ID)
	}
	req := kitConn("www.example.org", 443)
	base := e.Decide(ctx, req)
	if base.Action != Allow {
		t.Fatalf("base %+v", base)
	}
	if d := e.DecideAddrs(req, []netip.Addr{netip.MustParseAddr("93.184.216.34"), a}, base); d.Action != Deny || d.RuleID != r.ID || !strings.Contains(d.Reason, "of the kits") {
		t.Errorf("DecideAddrs with a denied address: %+v", d)
	}
	if d := e.DecideAddrs(req, []netip.Addr{netip.MustParseAddr("93.184.216.34")}, base); d.Action != Allow || d.RuleID != base.RuleID {
		t.Errorf("DecideAddrs: %+v", d)
	}

	dns := []struct {
		name    string
		install bool
		runtime bool
	}{
		{"dl.example.com", true, false},
		{"a.pkg.example.com", true, false},
		{"bad.pkg.example.com", false, false},
		{"www.example.org", false, true},
		{"bad.example.org", false, false},
		{"blocked-by-user.example.org", false, false},
		{"extra.example.net", true, true},
		{"api.agent.example", true, true},
		{"api.anthropic.com", false, false},
		{"api.bounded.example", false, true},
		{"host.sandpit.internal", true, true},
	}
	for _, phase := range []KitPhase{KitPhaseInstall, KitPhaseRuntime} {
		setKitPhase(t, e, phase)
		for _, c := range dns {
			want := c.install
			if phase == KitPhaseRuntime {
				want = c.runtime
			}
			if got := e.DNSAllowed(kitBox, c.name); got != want {
				t.Errorf("%s phase: DNSAllowed(%s) = %v", phase, c.name, got)
			}
		}
	}
	// The allow-all preset applies to the other sandboxes.
	if !e.DNSAllowed("other-box", "api.anthropic.com") {
		t.Error("DNSAllowed for a sandbox with no kit rules")
	}
}

// TestKitEngineAPI checks SetKitRules, SetKitPhase, Rules, RemoveRule,
// ForgetSandbox and Reload.
func TestKitEngineAPI(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := now
	e := newTestEngine(t, kitUserPolicy, Options{Now: func() time.Time { return clock }})

	if err := e.SetKitPhase(kitBox, KitPhaseRuntime); !errors.Is(err, ErrInvalid) {
		t.Errorf("SetKitPhase with no kit rules: %v", err)
	}
	if err := e.SetKitPhase(kitBox, KitPhaseNone); err != nil {
		t.Errorf("SetKitPhase(none) with no kit rules: %v", err)
	}
	if err := e.SetKitPhase(kitBox, KitPhase(7)); !errors.Is(err, ErrInvalid) {
		t.Errorf("SetKitPhase(7): %v", err)
	}
	if e.KitPhaseOf(kitBox) != KitPhaseNone || e.KitPhaseOf("") != KitPhaseNone {
		t.Error("a kit phase with no kit rules")
	}

	bad := []struct {
		name             string
		install, runtime []Rule
	}{
		{"source", []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Source: SourceUser}}, nil},
		{"sandbox", []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Sandbox: "other-box"}}, nil},
		{"phase", nil, []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, KitPhase: KitPhaseInstall}}},
		{"no hosts", []Rule{{Action: Allow, Kind: KindNetwork}}, nil},
		{"locked", []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Locked: true}}, nil},
		{"org ID", []Rule{{ID: "org-x", Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}}}, nil},
		{"same ID", []Rule{
			{ID: "x", Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}},
			{ID: "x", Action: Allow, Kind: KindNetwork, Hosts: []string{"b.example"}},
		}, nil},
		{"too many", make([]Rule, maxKitRules+1), nil},
	}
	for _, c := range bad {
		if err := e.SetKitRules(kitBox, c.install, c.runtime); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if err := e.SetKitRules("bad name!", nil, nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad sandbox name: %v", err)
	}
	if e.KitPhaseOf(kitBox) != KitPhaseNone {
		t.Fatal("a refused SetKitRules installed kit rules")
	}

	// No rules: the default deny of the kits.
	if err := e.SetKitRules(kitBox, nil, nil); err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(context.Background(), kitConn("dl.example.com", 443)); d.Action != Deny || d.RuleID != RuleKitDefaultDeny {
		t.Errorf("no kit rules: %+v", d)
	}
	// The same rule twice counts once.
	if err := e.SetKitRules(kitBox, append(kitInstallRules(), kitInstallRules()[0]), kitRuntimeRules()); err != nil {
		t.Fatal(err)
	}
	if e.KitPhaseOf(kitBox) != KitPhaseInstall {
		t.Errorf("phase %s", e.KitPhaseOf(kitBox))
	}
	list := e.Rules(kitBox, true)
	var kit []Rule
	for _, r := range list {
		if strings.HasPrefix(r.ID, string(PresetBalanced)+":") || r.ID == RulePresetAllowAll {
			t.Errorf("Rules lists the preset rule %s for a sandbox with kit rules", r.ID)
		}
		if r.Source == SourceKit {
			kit = append(kit, r)
		}
	}
	if len(kit) != len(kitInstallRules()) {
		t.Fatalf("kit rules of the install phase: %+v", kit)
	}
	for _, r := range kit {
		if !strings.HasPrefix(r.ID, "k-") || len(r.ID) != 10 || r.KitPhase != KitPhaseInstall || r.Sandbox != kitBox || !r.CreatedAt.Equal(now) {
			t.Errorf("kit rule %+v", r)
		}
	}
	if all := e.Rules("", true); !slices.ContainsFunc(all, func(r Rule) bool { return r.ID == kit[0].ID }) ||
		!slices.ContainsFunc(all, func(r Rule) bool { return r.ID == RulePresetAllowAll }) {
		t.Errorf("Rules(\"\") misses the kit rules or the preset")
	}
	if other := e.Rules("other-box", true); slices.ContainsFunc(other, func(r Rule) bool { return r.Source == SourceKit }) {
		t.Error("Rules of another sandbox lists the kit rules")
	}

	// A kit rule cannot be removed. The rules of the runtime phase count
	// too.
	setKitPhase(t, e, KitPhaseRuntime)
	if err := e.RemoveRule(kit[0].ID); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "kits") {
		t.Errorf("RemoveRule of a kit rule: %v", err)
	}

	// SetKitRules keeps the phase and the creation times.
	clock = now.Add(time.Hour)
	if err := e.SetKitRules(kitBox, kitInstallRules(), kitRuntimeRules()); err != nil {
		t.Fatal(err)
	}
	if e.KitPhaseOf(kitBox) != KitPhaseRuntime {
		t.Errorf("SetKitRules changed the phase to %s", e.KitPhaseOf(kitBox))
	}
	for _, r := range e.Rules(kitBox, false) {
		if r.Source == SourceKit && (!r.CreatedAt.Equal(now) || r.KitPhase != KitPhaseRuntime) {
			t.Errorf("kit rule after a new SetKitRules: %+v", r)
		}
	}

	// A reload of the policy file and a user rule keep the kit rules.
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"new.example"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"x.example"}, Source: SourceKit, Sandbox: kitBox, KitPhase: KitPhaseRuntime}); !errors.Is(err, ErrInvalid) {
		t.Errorf("AddRule of a kit rule: %v", err)
	}
	if e.KitPhaseOf(kitBox) != KitPhaseRuntime {
		t.Error("a change of the policy file removed the kit rules")
	}

	// KitPhaseNone removes the kit rules: the preset applies again.
	setKitPhase(t, e, KitPhaseNone)
	if d := e.Decide(context.Background(), kitConn("dl.example.com", 443)); d.Action != Allow || d.RuleID != RulePresetAllowAll {
		t.Errorf("after KitPhaseNone: %+v", d)
	}
	if err := e.SetKitRules(kitBox, kitInstallRules(), nil); err != nil {
		t.Fatal(err)
	}
	if err := e.ForgetSandbox(kitBox); err != nil {
		t.Fatal(err)
	}
	if e.KitPhaseOf(kitBox) != KitPhaseNone {
		t.Error("ForgetSandbox kept the kit rules")
	}
}
