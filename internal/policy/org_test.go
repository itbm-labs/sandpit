package policy

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// orgUserPolicy is a local policy that tries to widen the organisation
// policy in each way it can.
const orgUserPolicy = `default: allow-all
rules:
  - allow: network
    hosts: ["**"]
    id: user-all
  - allow: network
    hosts: ["10.0.0.0/8", "1.2.3.4", "5.6.7.8:443"]
    id: user-ips
  - allow: network
    hosts: ["host.sandpit.internal:8080"]
    id: host-8080
  - allow: http
    hosts: ["api.github.com"]
    methods: [GET, POST]
    id: user-gh
  - deny: network
    hosts: ["blocked-by-user.example"]
    id: user-deny
  - allow: http
    hosts: ["narrow.example"]
    methods: [GET]
    id: user-narrow
`

// testOrgRules are the rules of the test organisation policy.
func testOrgRules() []Rule {
	return []Rule{
		{ID: "anthropic", Action: Allow, Kind: KindNetwork, Hosts: []string{"api.anthropic.com", "*.npmjs.org"}},
		{ID: "pastebin", Action: Deny, Kind: KindNetwork, Hosts: []string{"**.pastebin.com", "pastebin.com", "9.9.9.0/24"}},
		{ID: "gh", Action: Allow, Kind: KindHTTP, Hosts: []string{"api.github.com"}, Methods: []string{"GET"}},
		{ID: "corp", Action: Allow, Kind: KindNetwork, Hosts: []string{"10.1.0.0/16", "8.8.8.8:53"}},
		{ID: "user-denied", Action: Allow, Kind: KindNetwork, Hosts: []string{"blocked-by-user.example", "narrow.example"}},
		{ID: "no-upload", Action: Deny, Kind: KindHTTP, Hosts: []string{"api.anthropic.com"}, Methods: []string{"PUT"}},
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"computed.example"}},
	}
}

func testOrg(mode OrgMode) *Org {
	return &Org{State: OrgActive, Name: "acme", Serial: 7, Mode: mode, Rules: testOrgRules()}
}

// computedOrgID is the ID of the organisation rule with no ID.
func computedOrgID(t *testing.T, e *Engine) string {
	t.Helper()
	for _, r := range e.Org().Rules {
		if r.Hosts[0] == "computed.example" {
			return r.ID
		}
	}
	t.Fatal("no computed organisation rule")
	return ""
}

func newOrgEngine(t *testing.T, policy string, opts Options, o *Org) *Engine {
	t.Helper()
	e := newTestEngine(t, policy, opts)
	if err := e.SetOrg(o); err != nil {
		t.Fatalf("SetOrg: %v", err)
	}
	return e
}

type orgCase struct {
	name     string
	req      Request
	action   Action
	ruleID   string
	http     bool
	byAddr   bool
	fromOrg  bool
	explicit bool
}

func runOrgCases(t *testing.T, e *Engine, cases []orgCase) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			d := e.Decide(context.Background(), tt.req)
			if d.Action != tt.action || d.RuleID != tt.ruleID {
				t.Fatalf("Decide(%+v) = %s %s (%s), want %s %s", tt.req, d.Action, d.RuleID, d.Reason, tt.action, tt.ruleID)
			}
			if d.HTTPRules != tt.http {
				t.Errorf("HTTPRules = %v, want %v", d.HTTPRules, tt.http)
			}
			if d.ByAddress != tt.byAddr {
				t.Errorf("ByAddress = %v, want %v", d.ByAddress, tt.byAddr)
			}
			if d.FromOrg() != tt.fromOrg {
				t.Errorf("FromOrg = %v, want %v", d.FromOrg(), tt.fromOrg)
			}
			if tt.fromOrg && !d.Explicit {
				t.Error("an organisation decision is not explicit")
			}
			if tt.explicit && !d.Explicit {
				t.Error("Explicit = false, want true")
			}
			if d.Reason == "" {
				t.Error("empty Reason")
			}
			if d.Rule != nil {
				if d.Rule.ID != d.RuleID {
					t.Errorf("Rule.ID = %q, RuleID = %q", d.Rule.ID, d.RuleID)
				}
				if d.Rule.Source == SourceOrg && !d.Rule.Locked {
					t.Error("an organisation rule is not locked")
				}
			}
			if strings.HasPrefix(d.RuleID, "org:") && d.Rule != nil {
				t.Errorf("Rule = %+v for a built-in organisation decision", d.Rule)
			}
		})
	}
}

func TestOrgDecideClosed(t *testing.T) {
	e := newOrgEngine(t, orgUserPolicy, Options{Approvals: func() bool { return true }}, testOrg(OrgModeClosed))
	computed := computedOrgID(t, e)
	runOrgCases(t, e, []orgCase{
		// Organisation allow rules allow, also over a local rule.
		{name: "org allow", req: conn("s1", "api.anthropic.com", 443), action: Allow, ruleID: "org-anthropic", http: true, fromOrg: true},
		{name: "org allow wildcard", req: conn("s1", "x.npmjs.org", 443), action: Allow, ruleID: "org-anthropic", fromOrg: true},
		{name: "org allow computed ID", req: conn("s1", "computed.example", 443), action: Allow, ruleID: computed, fromOrg: true},
		{name: "org allow by IP", req: Request{Sandbox: "s1", IP: ip("8.8.8.8"), Port: 53}, action: Allow, ruleID: "org-corp", byAddr: true, fromOrg: true},
		{name: "org CIDR opens a private address", req: Request{Sandbox: "s1", IP: ip("10.1.2.3"), Port: 22}, action: Allow, ruleID: "org-corp", byAddr: true, fromOrg: true},

		// The closed mode: local rules and the allow-all preset do not
		// open a destination that the organisation does not allow.
		{name: "not allowed name", req: conn("s1", "unknown.example", 443), action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "not allowed public IP", req: Request{Sandbox: "s1", IP: ip("1.2.3.4"), Port: 443}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "not allowed port", req: Request{Sandbox: "s1", IP: ip("8.8.8.8"), Port: 443}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "not allowed private address", req: Request{Sandbox: "s1", IP: ip("10.2.0.1"), Port: 22}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "loopback name", req: conn("s1", "localhost", 80), action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "allowed name dialled by a private address", req: Request{Sandbox: "s1", Host: "api.anthropic.com", IP: ip("10.2.0.1"), Port: 443}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "allowed name dialled by a public address", req: Request{Sandbox: "s1", Host: "api.anthropic.com", IP: ip("5.6.7.8"), Port: 443}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "allowed address with another name", req: Request{Sandbox: "s1", Host: "evil.example", IP: ip("8.8.8.8"), Port: 53}, action: Allow, ruleID: "org-corp", byAddr: true, fromOrg: true},

		// Organisation deny rules always win.
		{name: "org deny name", req: conn("s1", "pastebin.com", 443), action: Deny, ruleID: "org-pastebin", fromOrg: true},
		{name: "org deny deep name", req: conn("s1", "a.b.pastebin.com", 443), action: Deny, ruleID: "org-pastebin", fromOrg: true},
		{name: "org deny CIDR", req: Request{Sandbox: "s1", IP: ip("9.9.9.9"), Port: 443}, action: Deny, ruleID: "org-pastebin", fromOrg: true},
		{name: "org deny CIDR with an allowed name", req: Request{Sandbox: "s1", Host: "api.anthropic.com", IP: ip("9.9.9.9"), Port: 443}, action: Deny, ruleID: "org-pastebin", fromOrg: true},
		{name: "org http deny", req: httpReq("s1", "api.anthropic.com", 443, "PUT", "/v1/files"), action: Deny, ruleID: "org-no-upload", fromOrg: true},
		{name: "org http deny other method", req: httpReq("s1", "api.anthropic.com", 443, "POST", "/v1/messages"), action: Allow, ruleID: "org-anthropic", http: true, fromOrg: true},

		// A local deny rule can narrow an organisation allow.
		{name: "local deny wins over an org allow", req: conn("s1", "blocked-by-user.example", 443), action: Deny, ruleID: "user-deny", explicit: true},

		// Organisation HTTP allow rules: they let the host pass the
		// closed mode, and they narrow each request.
		{name: "org http rule connection", req: conn("s1", "api.github.com", 443), action: Allow, ruleID: "user-all", http: true, explicit: true},
		{name: "org http rule GET", req: httpReq("s1", "api.github.com", 443, "GET", "/user"), action: Allow, ruleID: "user-gh", http: true, explicit: true},
		{name: "org http rule POST over a local http rule", req: httpReq("s1", "api.github.com", 443, "POST", "/user"), action: Deny, ruleID: RuleOrgHTTPNotAllowed, http: true, fromOrg: true},
		{name: "local http rule narrows an org allow", req: httpReq("s1", "narrow.example", 443, "POST", "/"), action: Deny, ruleID: RuleHTTPNarrowed, http: true, explicit: true},
		{name: "local http rule allows", req: httpReq("s1", "narrow.example", 443, "GET", "/"), action: Allow, ruleID: "user-narrow", http: true, explicit: true},

		// The gateway and host services keep their built-in rules.
		{name: "host services rule", req: conn("s1", "host.sandpit.internal", 8080), action: Allow, ruleID: "host-8080", explicit: true},
		{name: "host services other port", req: conn("s1", "host.sandpit.internal", 8081), action: Deny, ruleID: RuleHostServices},
		{name: "gateway", req: Request{Sandbox: "s1", IP: ip("192.168.127.1"), Port: 80}, action: Deny, ruleID: RuleGateway},

		{name: "invalid request", req: conn("s1", "bad host", 443), action: Deny, ruleID: RuleInvalidRequest},
	})
}

func TestOrgDecideOpen(t *testing.T) {
	e := newOrgEngine(t, orgUserPolicy, Options{}, testOrg(OrgModeOpen))
	runOrgCases(t, e, []orgCase{
		{name: "local rules apply", req: conn("s1", "unknown.example", 443), action: Allow, ruleID: "user-all", explicit: true},
		{name: "local IP rule", req: Request{Sandbox: "s1", IP: ip("1.2.3.4"), Port: 443}, action: Allow, ruleID: "user-ips", byAddr: true, explicit: true},
		{name: "local IP rule over an allowed name", req: Request{Sandbox: "s1", Host: "api.anthropic.com", IP: ip("5.6.7.8"), Port: 443}, action: Allow, ruleID: "user-ips", http: true, byAddr: true, explicit: true},
		{name: "local private rule", req: Request{Sandbox: "s1", IP: ip("10.2.0.1"), Port: 22}, action: Allow, ruleID: "user-ips", byAddr: true, explicit: true},
		{name: "org deny", req: conn("s1", "pastebin.com", 443), action: Deny, ruleID: "org-pastebin", fromOrg: true},
		{name: "org deny CIDR", req: Request{Sandbox: "s1", IP: ip("9.9.9.9"), Port: 443}, action: Deny, ruleID: "org-pastebin", fromOrg: true},
		{name: "org http rule narrows", req: httpReq("s1", "api.github.com", 443, "POST", "/user"), action: Deny, ruleID: RuleOrgHTTPNotAllowed, http: true, fromOrg: true},
		{name: "org allow", req: conn("s1", "api.anthropic.com", 443), action: Allow, ruleID: "org-anthropic", http: true, fromOrg: true},
	})

	// An organisation allow rule allows over a local deny-all preset.
	e2 := newOrgEngine(t, "default: deny-all\n", Options{}, testOrg(OrgModeOpen))
	runOrgCases(t, e2, []orgCase{
		{name: "org allow over deny-all", req: conn("s1", "api.anthropic.com", 443), action: Allow, ruleID: "org-anthropic", http: true, fromOrg: true},
		{name: "deny-all default", req: conn("s1", "unknown.example", 443), action: Deny, ruleID: RulePresetDefault},
		{name: "org http rule does not open a host", req: conn("s1", "api.github.com", 443), action: Deny, ruleID: RulePresetDefault},
	})
}

func TestOrgInvalidFailsClosed(t *testing.T) {
	for _, state := range []OrgState{OrgInvalid, OrgExpired} {
		t.Run(string(state), func(t *testing.T) {
			o := testOrg(OrgModeOpen)
			o.State = state
			e := newOrgEngine(t, orgUserPolicy, Options{Approvals: func() bool { return true }}, o)
			for _, req := range []Request{
				conn("s1", "api.anthropic.com", 443),
				conn("s1", "unknown.example", 443),
				conn("s1", "host.sandpit.internal", 8080),
				httpReq("s1", "api.github.com", 443, "GET", "/user"),
				{Sandbox: "s1", IP: ip("10.1.2.3"), Port: 22},
				{Sandbox: "s1", IP: ip("1.2.3.4"), Port: 443},
			} {
				d := e.Decide(context.Background(), req)
				if d.Action != Deny || d.RuleID != RuleOrgInvalid || !d.Explicit || !d.FromOrg() || d.Rule != nil {
					t.Errorf("Decide(%+v) = %+v", req, d)
				}
				want := "is not valid"
				if state == OrgExpired {
					want = "has expired"
				}
				if !strings.Contains(d.Reason, want) {
					t.Errorf("reason %q has no %q", d.Reason, want)
				}
			}
			for _, name := range []string{"api.anthropic.com", "unknown.example", "registry.npmjs.org"} {
				if e.DNSAllowed("s1", name) {
					t.Errorf("DNSAllowed(%q) = true", name)
				}
			}
			if e.Intercept("s1", "api.github.com", 443) {
				t.Error("Intercept = true")
			}
			r := e.DeniedAddr("s1", ip("1.1.1.1"), 443)
			if r == nil || r.ID != RuleOrgInvalid || r.Source != SourceOrg || !r.Locked {
				t.Errorf("DeniedAddr = %+v", r)
			}
			base := Decision{Action: Allow, RuleID: "user-all"}
			if d := e.DecideAddrs(conn("s1", "unknown.example", 443), []netip.Addr{ip("1.1.1.1")}, base); d.Action != Deny || d.RuleID != RuleOrgInvalid {
				t.Errorf("DecideAddrs = %+v", d)
			}
			if len(e.Rules("", false)) != 6 {
				t.Errorf("an invalid policy added rules: %+v", e.Rules("", false))
			}
			if got := e.Org(); got == nil || got.State != state || got.Name != "acme" || len(got.Rules) != 0 {
				t.Errorf("Org() = %+v", got)
			}
		})
	}
}

func TestOrgPreset(t *testing.T) {
	t.Run("forced", func(t *testing.T) {
		o := testOrg(OrgModeOpen)
		o.Preset = PresetDenyAll
		e := newOrgEngine(t, "default: allow-all\n", Options{}, o)
		if p := e.Preset(); p != PresetDenyAll {
			t.Fatalf("Preset() = %s, want deny-all", p)
		}
		runOrgCases(t, e, []orgCase{
			{name: "allow-all is not used", req: conn("s1", "unknown.example", 443), action: Deny, ruleID: RulePresetDefault},
			{name: "no balanced rules", req: conn("s1", "pypi.org", 443), action: Deny, ruleID: RulePresetDefault},
			{name: "org allow", req: conn("s1", "api.anthropic.com", 443), action: Allow, ruleID: "org-anthropic", http: true, fromOrg: true},
		})
		for _, p := range []Preset{PresetAllowAll, PresetBalanced} {
			if err := e.SetPreset(p); !errors.Is(err, ErrLocked) {
				t.Errorf("SetPreset(%s) = %v, want ErrLocked", p, err)
			}
		}
		if err := e.SetPreset(PresetDenyAll); err != nil {
			t.Errorf("SetPreset(deny-all) = %v", err)
		}
		if e.DNSAllowed("s1", "unknown.example") {
			t.Error("DNSAllowed with a forced deny-all preset")
		}
		for _, r := range e.Rules("", true) {
			if r.Source == SourcePreset {
				t.Errorf("preset rule %s with a forced deny-all preset", r.ID)
			}
		}
	})
	t.Run("max", func(t *testing.T) {
		o := testOrg(OrgModeOpen)
		o.MaxPreset = PresetBalanced
		e := newOrgEngine(t, "default: allow-all\n", Options{}, o)
		if p := e.Preset(); p != PresetBalanced {
			t.Fatalf("Preset() = %s, want balanced", p)
		}
		runOrgCases(t, e, []orgCase{
			{name: "allow-all is limited", req: conn("s1", "unknown.example", 443), action: Deny, ruleID: RulePresetDefault},
			{name: "balanced rules", req: conn("s1", "pypi.org", 443), action: Allow, ruleID: "balanced:pypi"},
		})
		if err := e.SetPreset(PresetAllowAll); !errors.Is(err, ErrLocked) {
			t.Errorf("SetPreset(allow-all) = %v, want ErrLocked", err)
		}
		if err := e.SetPreset(PresetDenyAll); err != nil {
			t.Fatalf("SetPreset(deny-all) = %v", err)
		}
		if p := e.Preset(); p != PresetDenyAll {
			t.Errorf("Preset() = %s after SetPreset(deny-all)", p)
		}
		if err := e.SetPreset(PresetBalanced); err != nil {
			t.Fatalf("SetPreset(balanced) = %v", err)
		}
		found := false
		for _, r := range e.Rules("", true) {
			found = found || r.ID == "balanced:pypi"
		}
		if !found {
			t.Error("Rules(includePreset) has no balanced rules")
		}
		// Without the organisation policy, the preset of the file applies
		// again.
		if err := e.SetPreset(PresetDenyAll); err != nil {
			t.Fatal(err)
		}
		if err := e.SetOrg(nil); err != nil {
			t.Fatal(err)
		}
		if p := e.Preset(); p != PresetDenyAll {
			t.Errorf("Preset() = %s after SetOrg(nil)", p)
		}
		if err := e.SetPreset(PresetAllowAll); err != nil {
			t.Errorf("SetPreset(allow-all) with no organisation policy = %v", err)
		}
	})
	t.Run("file keeps the user preset", func(t *testing.T) {
		o := testOrg(OrgModeOpen)
		o.MaxPreset = PresetDenyAll
		e := newOrgEngine(t, "default: allow-all\n", Options{}, o)
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
		if p := e.Preset(); p != PresetDenyAll {
			t.Errorf("Preset() = %s after Reload", p)
		}
		if err := e.SetOrg(nil); err != nil {
			t.Fatal(err)
		}
		if p := e.Preset(); p != PresetAllowAll {
			t.Errorf("Preset() = %s, want the allow-all of the file", p)
		}
	})
}

func TestOrgApprovals(t *testing.T) {
	on := func() bool { return true }
	t.Run("off", func(t *testing.T) {
		o := testOrg(OrgModeOpen)
		o.Approvals = OrgApprovalsOff
		e := newOrgEngine(t, "default: balanced\n", Options{Approvals: on}, o)
		runOrgCases(t, e, []orgCase{
			{name: "deny, not ask", req: conn("s1", "unknown.example", 443), action: Deny, ruleID: RulePresetDefault},
			{name: "rules still allow", req: conn("s1", "pypi.org", 443), action: Allow, ruleID: "balanced:pypi"},
		})
		if e.DNSAllowed("s1", "unknown.example") {
			t.Error("DNSAllowed counts approvals that are off")
		}
		if got := e.Org(); got.Approvals != OrgApprovalsOff {
			t.Errorf("Org().Approvals = %q", got.Approvals)
		}
	})
	t.Run("allowed", func(t *testing.T) {
		e := newOrgEngine(t, "default: balanced\n", Options{Approvals: on}, testOrg(OrgModeOpen))
		runOrgCases(t, e, []orgCase{
			{name: "ask", req: conn("s1", "unknown.example", 443), action: Ask, ruleID: RulePresetDefault},
		})
		if !e.DNSAllowed("s1", "unknown.example") {
			t.Error("DNSAllowed with approvals on")
		}
		if got := e.Org(); got.Approvals != OrgApprovalsAllowed || got.Mode != OrgModeOpen {
			t.Errorf("Org() = %+v", got)
		}
	})
	t.Run("closed", func(t *testing.T) {
		e := newOrgEngine(t, "default: deny-all\n", Options{Approvals: on}, testOrg(""))
		runOrgCases(t, e, []orgCase{
			{name: "ask for a host that only an org http rule names", req: conn("s1", "api.github.com", 443), action: Ask, ruleID: RulePresetDefault, http: true},
			{name: "no ask for a host that the org does not allow", req: conn("s1", "unknown.example", 443), action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
			{name: "no ask for an address that the org does not allow", req: Request{Sandbox: "s1", IP: ip("1.1.1.1"), Port: 443}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
			{name: "no ask for an org allow", req: conn("s1", "api.anthropic.com", 443), action: Allow, ruleID: "org-anthropic", http: true, fromOrg: true},
		})
		if got := e.Org(); got.Mode != OrgModeClosed {
			t.Errorf("Org().Mode = %q, want closed", got.Mode)
		}
	})
}

// TestOrgClosedDenyExplicit checks that, in the closed mode, a deny for a
// destination that the organisation does not allow is explicit, so that
// an implicit allow of the gateway cannot replace it.
func TestOrgClosedDenyExplicit(t *testing.T) {
	o := testOrg(OrgModeClosed)
	o.Approvals = OrgApprovalsOff
	o.Rules = append(o.Rules, Rule{ID: "ip-http", Action: Allow, Kind: KindHTTP, Hosts: []string{"7.7.7.0/24"}, Methods: []string{"GET"}})
	e := newOrgEngine(t, "default: deny-all\n", Options{}, o)
	runOrgCases(t, e, []orgCase{
		// The guest chose an address that an organisation HTTP rule
		// names, but the gateway dials the host name.
		{name: "name with an address of an org http rule", req: Request{Sandbox: "s1", Host: "mcp.example", IP: ip("7.7.7.7"), Port: 443}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "same at PhaseHTTP", req: Request{Sandbox: "s1", Host: "mcp.example", IP: ip("7.7.7.7"), Port: 443, Phase: PhaseHTTP, Method: "GET", Path: "/"}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		{name: "loopback name with an allowed address", req: Request{Sandbox: "s1", Host: "localhost", IP: ip("8.8.8.8"), Port: 53}, action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
		// The organisation allows the destination: the default deny of
		// the preset stays.
		{name: "address of an org http rule", req: Request{Sandbox: "s1", IP: ip("7.7.7.7"), Port: 443}, action: Deny, ruleID: RulePresetDefault},
		{name: "name of an org http rule", req: conn("s1", "api.github.com", 443), action: Deny, ruleID: RulePresetDefault},
	})
}

// orgHook is the decision hook of the test organisation.
func orgHook() *fakeHook {
	return &fakeHook{name: "opa", fn: func(r Request) (Action, error) {
		switch {
		case strings.HasSuffix(r.Host, ".corp.example"):
			return Allow, nil
		case r.Host == "blocked.example":
			return Deny, nil
		}
		return "", nil
	}}
}

func TestOrgHooks(t *testing.T) {
	const policy = `default: deny-all
rules:
  - allow: network
    hosts: ["blocked.example", "user-only.example"]
    id: user-allow
  - deny: network
    hosts: ["denied.corp.example"]
    id: user-deny
  - allow: http
    hosts: ["git.corp.example"]
    methods: [GET]
    id: corp-get
  - allow: network
    hosts: ["host.sandpit.internal:8080"]
    id: host-8080
`
	user := &fakeHook{name: "user", fn: func(Request) (Action, error) { return Allow, nil }}
	opa := orgHook()
	panicking := &fakeHook{name: "panicking", fn: func(Request) (Action, error) { panic("boom") }}

	t.Run("closed", func(t *testing.T) {
		o := testOrg(OrgModeClosed)
		o.DecisionHooks = []DecisionHook{panicking, opa}
		e := newOrgEngine(t, policy, Options{Hooks: []DecisionHook{user}}, o)
		runOrgCases(t, e, []orgCase{
			{name: "org hook allows over deny-all", req: conn("s1", "build.corp.example", 443), action: Allow, ruleID: "org:hook:opa", fromOrg: true},
			{name: "org hook allow is narrowed", req: httpReq("s1", "git.corp.example", 443, "POST", "/x"), action: Deny, ruleID: RuleHTTPNarrowed, http: true, explicit: true},
			{name: "org hook allow and a local http rule", req: httpReq("s1", "git.corp.example", 443, "GET", "/x"), action: Allow, ruleID: "corp-get", http: true, explicit: true},
			{name: "local deny wins over an org hook allow", req: conn("s1", "denied.corp.example", 443), action: Deny, ruleID: "user-deny", explicit: true},
			{name: "org hook denies over a local allow", req: conn("s1", "blocked.example", 443), action: Deny, ruleID: "org:hook:opa", fromOrg: true},
			{name: "org hooks abstain", req: conn("s1", "user-only.example", 443), action: Deny, ruleID: RuleOrgNotAllowed, fromOrg: true},
			{name: "org hook allows an address", req: Request{Sandbox: "s1", Host: "x.corp.example", IP: ip("7.7.7.7"), Port: 443}, action: Allow, ruleID: "org:hook:opa", fromOrg: true},
			{name: "org rule first", req: conn("s1", "api.anthropic.com", 443), action: Allow, ruleID: "org-anthropic", http: true, fromOrg: true},
			{name: "host services", req: conn("s1", "host.sandpit.internal", 8080), action: Allow, ruleID: "host-8080", explicit: true},
		})
		if n := user.calls.Load(); n != 0 {
			t.Errorf("the user hook ran %d times in the closed mode", n)
		}

		// Org hooks do not run for a destination that an organisation
		// rule matches, nor for host services and the gateway.
		opa.calls.Store(0)
		for _, req := range []Request{
			conn("s1", "api.anthropic.com", 443),
			conn("s1", "pastebin.com", 443),
			{Sandbox: "s1", IP: ip("10.1.2.3"), Port: 22},
			conn("s1", "host.sandpit.internal", 8080),
			conn("s1", "gateway.sandpit.internal", 80),
		} {
			e.Decide(context.Background(), req)
		}
		if n := opa.calls.Load(); n != 0 {
			t.Errorf("the org hook ran %d times", n)
		}

		// An org hook gets the normalised request with no query string.
		e.Decide(context.Background(), Request{Sandbox: "s1", Host: "X.Corp.Example.", IP: ip("::ffff:7.7.7.7"), Port: 443,
			Phase: PhaseHTTP, Method: "GET", Path: "/a?token=secret"})
		got := opa.last.Load()
		if got.Host != "x.corp.example" || got.IP != ip("7.7.7.7") || got.Path != "/a" || got.Method != "GET" {
			t.Errorf("hook request %+v", got)
		}

		// With org hooks, DNS is not limited to the names of the rules.
		if !e.DNSAllowed("s1", "user-only.example") {
			t.Error("DNSAllowed refuses a name that a local rule allows")
		}
		if e.DNSAllowed("s1", "pastebin.com") {
			t.Error("DNSAllowed allows a name that an org rule denies")
		}
	})

	t.Run("open", func(t *testing.T) {
		user.calls.Store(0)
		opa := orgHook()
		o := testOrg(OrgModeOpen)
		o.DecisionHooks = []DecisionHook{opa}
		e := newOrgEngine(t, policy, Options{Hooks: []DecisionHook{user}}, o)
		runOrgCases(t, e, []orgCase{
			{name: "org hook denies over a local allow", req: conn("s1", "blocked.example", 443), action: Deny, ruleID: "org:hook:opa", fromOrg: true},
			{name: "org hook abstains, local rule", req: conn("s1", "user-only.example", 443), action: Allow, ruleID: "user-allow", explicit: true},
			{name: "org hook abstains, user hook", req: conn("s1", "other.example", 443), action: Allow, ruleID: "hook:user"},
			{name: "org hook before the user hook", req: conn("s1", "x.corp.example", 443), action: Allow, ruleID: "org:hook:opa", fromOrg: true},
		})
		user.calls.Store(0)
		opa.calls.Store(0)
		e.Decide(context.Background(), conn("s1", "other.example", 443))
		if opa.calls.Load() != 1 || user.calls.Load() != 1 {
			t.Errorf("calls: org %d, user %d", opa.calls.Load(), user.calls.Load())
		}
	})
}

func TestOrgRules(t *testing.T) {
	e := newOrgEngine(t, orgUserPolicy, Options{}, testOrg(OrgModeClosed))
	got := e.Org()
	if got.State != OrgActive || got.Name != "acme" || got.Serial != 7 || len(got.Rules) != 7 {
		t.Fatalf("Org() = %+v", got)
	}
	for i, r := range got.Rules {
		if r.Source != SourceOrg || !r.Locked || r.Sandbox != "" {
			t.Errorf("rule %d: %+v", i, r)
		}
		if r.Hosts[0] == "computed.example" {
			if !strings.HasPrefix(r.ID, "o-") || len(r.ID) != 10 {
				t.Errorf("computed ID %q", r.ID)
			}
		} else if !strings.HasPrefix(r.ID, "org-") {
			t.Errorf("ID %q has no org- prefix", r.ID)
		}
	}
	// Org returns a copy.
	got.Rules[0].Hosts[0] = "changed.example"
	got.Rules = nil
	if e.Org().Rules[0].Hosts[0] != "api.anthropic.com" {
		t.Error("a change of the copy changed the engine")
	}

	// Rules lists the organisation rules first, for each scope.
	for _, sb := range []string{"", "box"} {
		rules := e.Rules(sb, false)
		if len(rules) < 7 {
			t.Fatalf("Rules(%q) = %+v", sb, rules)
		}
		for i := range 7 {
			if rules[i].Source != SourceOrg {
				t.Errorf("Rules(%q)[%d] = %+v", sb, i, rules[i])
			}
		}
		for _, r := range rules[7:] {
			if r.Source == SourceOrg {
				t.Errorf("Rules(%q): org rule %s after a local rule", sb, r.ID)
			}
		}
	}

	if err := e.RemoveRule("org-anthropic"); !errors.Is(err, ErrLocked) {
		t.Errorf("RemoveRule(org rule) = %v, want ErrLocked", err)
	}
	if err := e.RemoveScope(""); err != nil {
		t.Fatal(err)
	}
	if n := len(e.Rules("", false)); n != 7 {
		t.Errorf("RemoveScope removed organisation rules: %d rules", n)
	}
	if strings.Contains(readFile(t, e.impl.opts.Path), "org-") {
		t.Errorf("organisation rules in the policy file:\n%s", readFile(t, e.impl.opts.Path))
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if e.Org() == nil || len(e.Rules("", false)) != 7 {
		t.Error("Reload removed the organisation layer")
	}
	if d := e.Decide(context.Background(), conn("s1", "unknown.example", 443)); d.RuleID != RuleOrgNotAllowed {
		t.Errorf("after Reload: %+v", d)
	}
}

func TestOrgAddRule(t *testing.T) {
	allow := func(host string) Rule { return Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{host}} }
	tests := []struct {
		name string
		mode OrgMode
		r    Rule
		want error
	}{
		{"org source", OrgModeOpen, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Source: SourceOrg}, ErrInvalid},
		{"locked", OrgModeOpen, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Locked: true}, ErrInvalid},
		{"ID of an org rule", OrgModeOpen, Rule{ID: "org-anthropic", Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}}, ErrInvalid},
		{"org ID prefix", OrgModeOpen, Rule{ID: "org-mine", Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}}, ErrInvalid},
		{"org deny name", OrgModeOpen, allow("pastebin.com"), ErrLocked},
		{"org deny name and port", OrgModeOpen, allow("pastebin.com:443"), ErrLocked},
		{"org deny deep name", OrgModeOpen, allow("a.pastebin.com"), ErrLocked},
		{"org deny IP", OrgModeOpen, allow("9.9.9.9"), ErrLocked},
		{"org deny CIDR", OrgModeOpen, allow("9.9.9.0/25"), ErrLocked},
		{"wider than an org deny CIDR", OrgModeOpen, allow("9.9.0.0/16"), nil},
		{"wildcard under an org deny", OrgModeOpen, allow("*.pastebin.com"), nil},
		{"http allow of an org deny", OrgModeOpen, Rule{Action: Allow, Kind: KindHTTP, Hosts: []string{"pastebin.com"}}, ErrLocked},
		{"deny is always accepted", OrgModeOpen, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"pastebin.com"}}, nil},
		{"open mode any host", OrgModeOpen, allow("unknown.example"), nil},
		{"open mode any IP", OrgModeOpen, allow("1.1.1.1"), nil},

		{"closed: not allowed name", OrgModeClosed, allow("unknown.example"), ErrLocked},
		{"closed: allowed name", OrgModeClosed, allow("api.anthropic.com:443"), nil},
		{"closed: allowed wildcard name", OrgModeClosed, allow("pkg.npmjs.org"), nil},
		{"closed: name of an org http rule", OrgModeClosed, allow("api.github.com"), nil},
		{"closed: wildcard", OrgModeClosed, allow("*.unknown.example"), nil},
		{"closed: allowed CIDR", OrgModeClosed, allow("10.1.2.3:22"), nil},
		{"closed: overlapping CIDR", OrgModeClosed, allow("10.0.0.0/8"), nil},
		{"closed: not allowed IP", OrgModeClosed, allow("1.1.1.1"), ErrLocked},
		{"closed: not allowed port", OrgModeClosed, allow("8.8.8.8:443"), ErrLocked},
		{"closed: allowed port", OrgModeClosed, allow("8.8.8.8:53"), nil},
		{"closed: host services", OrgModeClosed, allow("host.sandpit.internal:9000"), nil},
		{"closed: second host not allowed", OrgModeClosed, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.anthropic.com", "unknown.example"}}, ErrLocked},
		{"closed: approval", OrgModeClosed, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"unknown.example:443"}, Source: SourceApproval}, ErrLocked},
		{"closed: env rule is kept", OrgModeClosed, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"unknown.example"}, Source: SourceEnv, Sandbox: "box"}, nil},
		{"closed: deny", OrgModeClosed, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"unknown.example"}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newOrgEngine(t, "", Options{}, testOrg(tt.mode))
			added, err := e.AddRule(tt.r)
			if !errors.Is(err, tt.want) || tt.want == nil && err != nil {
				t.Fatalf("AddRule(%+v) = %v, want %v", tt.r, err, tt.want)
			}
			if err == nil && added.Source == SourceOrg {
				t.Errorf("added %+v", added)
			}
			if errors.Is(err, ErrLocked) && !strings.Contains(err.Error(), "organisation policy") {
				t.Errorf("error %q does not name the organisation policy", err)
			}
		})
	}

	// The computed ID of an organisation rule.
	e := newOrgEngine(t, "", Options{}, testOrg(OrgModeOpen))
	id := computedOrgID(t, e)
	if _, err := e.AddRule(Rule{ID: id, Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("AddRule with the ID %s = %v, want ErrInvalid", id, err)
	}

	// With decision hooks, a closed policy can allow each host.
	o := testOrg(OrgModeClosed)
	o.DecisionHooks = []DecisionHook{orgHook()}
	e = newOrgEngine(t, "", Options{}, o)
	if _, err := e.AddRule(allow("unknown.example")); err != nil {
		t.Errorf("AddRule with org hooks: %v", err)
	}
	if _, err := e.AddRule(allow("pastebin.com")); !errors.Is(err, ErrLocked) {
		t.Errorf("AddRule of an org deny with org hooks: %v", err)
	}

	// A policy that is not valid does not refuse rules.
	o = testOrg(OrgModeClosed)
	o.State = OrgInvalid
	e = newOrgEngine(t, "", Options{}, o)
	if _, err := e.AddRule(allow("pastebin.com")); err != nil {
		t.Errorf("AddRule with an invalid org policy: %v", err)
	}
}

func TestSetOrgErrors(t *testing.T) {
	good := func() *Org { return testOrg(OrgModeClosed) }
	manyRules := good()
	for i := range maxOrgRules + 1 {
		manyRules.Rules = append(manyRules.Rules, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{fmt.Sprintf("h%d.example", i)}})
	}
	manyHooks := good()
	for range maxOrgHooks + 1 {
		manyHooks.DecisionHooks = append(manyHooks.DecisionHooks, orgHook())
	}
	tests := []struct {
		name string
		edit func(o *Org)
	}{
		{"unknown state", func(o *Org) { o.State = "broken" }},
		{"unknown mode", func(o *Org) { o.Mode = "half" }},
		{"unknown preset", func(o *Org) { o.Preset = "some" }},
		{"unknown max preset", func(o *Org) { o.MaxPreset = "some" }},
		{"preset wider than max", func(o *Org) { o.Preset, o.MaxPreset = PresetAllowAll, PresetBalanced }},
		{"unknown approvals", func(o *Org) { o.Approvals = "maybe" }},
		{"rule with a sandbox", func(o *Org) { o.Rules[0].Sandbox = "box" }},
		{"rule with a source", func(o *Org) { o.Rules[0].Source = SourceUser }},
		{"rule with a kit phase", func(o *Org) { o.Rules[0].KitPhase = KitPhaseInstall }},
		{"bad pattern", func(o *Org) { o.Rules[0].Hosts = []string{"*.*"} }},
		{"bad method", func(o *Org) { o.Rules[2].Methods = []string{"get"} }},
		{"ask rule", func(o *Org) { o.Rules[0].Action = Ask }},
		{"bad ID", func(o *Org) { o.Rules[0].ID = "a b" }},
		{"long ID", func(o *Org) { o.Rules[0].ID = strings.Repeat("a", 61) }},
		{"same ID", func(o *Org) { o.Rules[1].ID = o.Rules[0].ID }},
		{"too many rules", func(o *Org) { *o = *manyRules }},
		{"too many hooks", func(o *Org) { *o = *manyHooks }},
		{"missing hook", func(o *Org) { o.DecisionHooks = []DecisionHook{nil} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEngine(t, orgUserPolicy, Options{})
			o := good()
			tt.edit(o)
			err := e.SetOrg(o)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("SetOrg = %v, want ErrInvalid", err)
			}
			// The engine fails closed.
			if d := e.Decide(context.Background(), conn("s1", "api.anthropic.com", 443)); d.RuleID != RuleOrgInvalid {
				t.Errorf("Decide after a failed SetOrg: %+v", d)
			}
			if got := e.Org(); got == nil || got.State != OrgInvalid {
				t.Errorf("Org() = %+v", got)
			}
		})
	}

	// A good policy after a bad one applies.
	e := newTestEngine(t, orgUserPolicy, Options{})
	if err := e.SetOrg(&Org{State: "broken"}); err == nil {
		t.Fatal("no error")
	}
	if err := e.SetOrg(good()); err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(context.Background(), conn("s1", "api.anthropic.com", 443)); d.RuleID != "org-anthropic" {
		t.Errorf("Decide: %+v", d)
	}

	// The same rule twice is one rule.
	o := good()
	o.Rules = append(o.Rules, o.Rules[0], Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"computed.example"}})
	if err := e.SetOrg(o); err != nil {
		t.Fatalf("SetOrg with a rule twice: %v", err)
	}
	if n := len(e.Org().Rules); n != 7 {
		t.Errorf("%d rules, want 7", n)
	}

	// No policy, and the state none, remove the layer.
	for _, o := range []*Org{nil, {State: OrgNone, Rules: testOrgRules()}} {
		if err := e.SetOrg(good()); err != nil {
			t.Fatal(err)
		}
		if err := e.SetOrg(o); err != nil {
			t.Fatal(err)
		}
		if e.Org() != nil {
			t.Errorf("SetOrg(%+v) kept the layer", o)
		}
		if d := e.Decide(context.Background(), conn("s1", "unknown.example", 443)); d.RuleID != "user-all" {
			t.Errorf("Decide with no organisation policy: %+v", d)
		}
		if n := len(e.Rules("", false)); n != 6 {
			t.Errorf("%d rules with no organisation policy", n)
		}
	}
}

func TestOrgDNSAllowed(t *testing.T) {
	var on atomic.Bool
	closed := newOrgEngine(t, orgUserPolicy, Options{Approvals: on.Load}, testOrg(OrgModeClosed))
	open := newOrgEngine(t, "default: balanced\n", Options{Approvals: on.Load}, testOrg(OrgModeOpen))
	tests := []struct {
		e            *Engine
		name         string
		off, onValue bool
	}{
		{closed, "api.anthropic.com", true, true},
		{closed, "x.npmjs.org", true, true},
		{closed, "computed.example", true, true},
		{closed, "api.github.com", true, true},
		{closed, "unknown.example", false, false},
		{closed, "pastebin.com", false, false},
		{closed, "a.pastebin.com", false, false},
		{closed, "host.sandpit.internal", true, true},
		{closed, "localhost", false, false},
		{open, "api.anthropic.com", true, true},
		{open, "registry.npmjs.org", true, true},
		{open, "unknown.example", false, true},
		{open, "pastebin.com", false, false},
		{open, "api.github.com", true, true},
	}
	for _, tt := range tests {
		on.Store(false)
		if got := tt.e.DNSAllowed("s1", tt.name); got != tt.off {
			t.Errorf("approvals off: DNSAllowed(%q) = %v, want %v (closed %v)", tt.name, got, tt.off, tt.e == closed)
		}
		on.Store(true)
		if got := tt.e.DNSAllowed("s1", tt.name); got != tt.onValue {
			t.Errorf("approvals on: DNSAllowed(%q) = %v, want %v (closed %v)", tt.name, got, tt.onValue, tt.e == closed)
		}
	}
}

func TestOrgAddressHelpers(t *testing.T) {
	o := testOrg(OrgModeClosed)
	o.Rules = append(o.Rules,
		Rule{ID: "ip-name", Action: Allow, Kind: KindNetwork, Hosts: []string{"ip-http.example"}},
		Rule{ID: "ip-http", Action: Allow, Kind: KindHTTP, Hosts: []string{"7.7.7.0/24"}, Methods: []string{"GET"}},
	)
	e := newOrgEngine(t, orgUserPolicy, Options{}, o)

	// DeniedAddr: organisation deny rules first.
	r := e.DeniedAddr("s1", ip("9.9.9.9"), 443)
	if r == nil || r.ID != "org-pastebin" || r.Source != SourceOrg || !r.Locked {
		t.Errorf("DeniedAddr(9.9.9.9) = %+v", r)
	}
	if r := e.DeniedAddr("s1", ip("::ffff:9.9.9.9"), 0); r == nil || r.ID != "org-pastebin" {
		t.Errorf("DeniedAddr(mapped) = %+v", r)
	}
	if r := e.DeniedAddr("s1", ip("1.1.1.1"), 443); r != nil {
		t.Errorf("DeniedAddr(1.1.1.1) = %+v", r)
	}

	// DecideAddrs: an organisation deny rule for an address of the name.
	req := conn("s1", "api.anthropic.com", 443)
	base := e.Decide(context.Background(), req)
	if base.Action != Allow || base.ByAddress {
		t.Fatalf("base %+v", base)
	}
	if d := e.DecideAddrs(req, []netip.Addr{ip("1.1.1.1"), ip("9.9.9.5")}, base); d.Action != Deny || d.RuleID != "org-pastebin" || !d.FromOrg() {
		t.Errorf("DecideAddrs with a denied address: %+v", d)
	}
	if d := e.DecideAddrs(req, []netip.Addr{ip("1.1.1.1")}, base); d.Action != Allow || d.RuleID != "org-anthropic" {
		t.Errorf("DecideAddrs: %+v", d)
	}

	// DecideAddrs: the organisation HTTP rules of an address of the name.
	post := httpReq("s1", "ip-http.example", 443, "POST", "/x")
	base = e.Decide(context.Background(), post)
	if base.Action != Allow || base.RuleID != "org-ip-name" {
		t.Fatalf("base %+v", base)
	}
	if d := e.DecideAddrs(post, []netip.Addr{ip("7.7.7.7")}, base); d.Action != Deny || d.RuleID != RuleOrgHTTPNotAllowed || !d.HTTPRules {
		t.Errorf("DecideAddrs POST: %+v", d)
	}
	get := httpReq("s1", "ip-http.example", 443, "GET", "/x")
	base = e.Decide(context.Background(), get)
	if d := e.DecideAddrs(get, []netip.Addr{ip("7.7.7.7")}, base); d.Action != Allow || d.RuleID != "org-ip-http" || !d.HTTPRules {
		t.Errorf("DecideAddrs GET: %+v", d)
	}
	connReq := conn("s1", "ip-http.example", 443)
	base = e.Decide(context.Background(), connReq)
	if d := e.DecideAddrs(connReq, []netip.Addr{ip("7.7.7.7")}, base); d.Action != Allow || !d.HTTPRules {
		t.Errorf("DecideAddrs connection: %+v", d)
	}

	// Intercept: organisation HTTP rules count.
	if !e.Intercept("s1", "api.github.com", 443) {
		t.Error("Intercept(api.github.com) = false")
	}
	if !e.Intercept("s1", "api.anthropic.com", 443) {
		t.Error("Intercept(api.anthropic.com) = false; an organisation HTTP deny rule applies")
	}
	if e.Intercept("s1", "x.npmjs.org", 443) {
		t.Error("Intercept(x.npmjs.org) = true")
	}
	if e.Intercept("s1", "bad host", 443) {
		t.Error("Intercept of a bad host")
	}
}

func TestOrgFromOrg(t *testing.T) {
	tests := []struct {
		d    Decision
		want bool
	}{
		{Decision{RuleID: RuleOrgInvalid}, true},
		{Decision{RuleID: RuleOrgNotAllowed}, true},
		{Decision{RuleID: RuleOrgHTTPNotAllowed}, true},
		{Decision{RuleID: RuleOrgHookPrefix + "opa"}, true},
		{Decision{RuleID: "org-x", Rule: &Rule{ID: "org-x", Source: SourceOrg}}, true},
		{Decision{RuleID: "org-x", Rule: &Rule{ID: "org-x", Source: SourceUser}}, false},
		{Decision{RuleID: "hook:opa"}, false},
		{Decision{RuleID: RulePresetDefault}, false},
	}
	for _, tt := range tests {
		if got := tt.d.FromOrg(); got != tt.want {
			t.Errorf("FromOrg(%+v) = %v, want %v", tt.d, got, tt.want)
		}
	}
}

// TestOrgConcurrent changes the organisation layer while other goroutines
// decide. Run it with -race.
func TestOrgConcurrent(t *testing.T) {
	e := newTestEngine(t, orgUserPolicy, Options{})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				d := e.Decide(context.Background(), conn("s1", "pastebin.com", 443))
				if d.Action == Allow && d.RuleID != "user-all" {
					t.Errorf("Decide: %+v", d)
				}
				e.DNSAllowed("s1", "unknown.example")
				e.Rules("", true)
				e.Org()
			}
		})
	}
	for i := range 200 {
		var o *Org
		switch i % 3 {
		case 0:
			o = testOrg(OrgModeClosed)
		case 1:
			o = testOrg(OrgModeOpen)
			o.State = OrgExpired
		}
		if err := e.SetOrg(o); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}
