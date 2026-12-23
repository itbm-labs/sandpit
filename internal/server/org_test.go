package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeOrg is an OrgPolicy for the tests. Reload installs next when it is
// set.
type fakeOrg struct {
	mu      sync.Mutex
	b       *orgpolicy.Bundle
	st      orgpolicy.Status
	next    *orgpolicy.Status
	reloads int
}

func (f *fakeOrg) Current() (*orgpolicy.Bundle, orgpolicy.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.b, f.st
}

func (f *fakeOrg) Reload() (*orgpolicy.Bundle, orgpolicy.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reloads++
	if f.next != nil {
		f.b, f.st, f.next = nil, *f.next, nil
	}
	return f.b, f.st
}

// testOrgBundle returns an active bundle in the closed mode with a forced
// preset, approvals off, a decision hook, an allow rule, a deny rule and
// limits.
func testOrgBundle() (*orgpolicy.Bundle, orgpolicy.Status) {
	issued := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	b := &orgpolicy.Bundle{
		KeyID:  "0123456789abcdef",
		Digest: "sha256:" + strings.Repeat("ab", 32),
		Doc: orgpolicy.Document{
			Metadata: orgpolicy.Metadata{Name: "acme", Serial: 3, Issued: issued, Expires: issued.AddDate(0, 3, 0)},
			Network: orgpolicy.Network{
				Mode:      orgpolicy.ModeClosed,
				Preset:    orgpolicy.PresetBalanced,
				Approvals: orgpolicy.SwitchOff,
				Rules: []orgpolicy.Rule{
					{ID: "allow", Action: "allow", Kind: "network", Hosts: []string{"allowed.example"}},
					{ID: "deny", Action: "deny", Kind: "network", Hosts: []string{"denied.example"}},
				},
				DecisionHooks: []config.DecisionHook{{URL: "https://hook.example/decide"}},
			},
			Sandboxes: orgpolicy.Sandboxes{
				Backends:       []string{"gvisor"},
				WorkspaceModes: []string{"clone", "review"},
				SSHAgent:       orgpolicy.SwitchOff,
				BrowserShim:    orgpolicy.SwitchAllowed,
				Docker:         orgpolicy.SwitchOff,
				Plugins:        orgpolicy.SwitchOff,
			},
			Secrets: orgpolicy.Secrets{Helpers: []string{"vault"}, ImportEnv: orgpolicy.SwitchOff},
			Kits:    orgpolicy.Kits{DenyAll: true, DeniedCapabilities: []string{"host-port"}},
			Mirror:  orgpolicy.Mirror{HostCredentials: orgpolicy.SwitchOff},
			EventSinks: []config.EventSink{
				{Name: "siem", Type: "syslog"},
			},
		},
	}
	st := orgpolicy.Status{
		State: orgpolicy.StateActive, Dir: "/etc/sandpit/org-policy", Name: "acme", Serial: 3,
		Issued: issued, Expires: issued.AddDate(0, 3, 0), KeyID: b.KeyID, Digest: b.Digest,
	}
	return b, st
}

// orgHarness starts a harness with the organisation policy of
// testOrgBundle in the API and in the policy engine.
func orgHarness(t *testing.T) (*harness, *fakeOrg) {
	t.Helper()
	b, st := testOrgBundle()
	org := &fakeOrg{b: b, st: st}
	h := newHarness(t, func(o *Options) { o.Org = org })
	err := h.pol.SetOrg(&policy.Org{
		State:     policy.OrgActive,
		Name:      "acme",
		Serial:    3,
		Mode:      policy.OrgModeClosed,
		Preset:    policy.PresetBalanced,
		Approvals: policy.OrgApprovalsOff,
		Rules: []policy.Rule{
			{ID: "allow", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"allowed.example"}},
			{ID: "deny", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"denied.example"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return h, org
}

// expectOrgLocked checks a 403 org_locked answer.
func expectOrgLocked(t *testing.T, e api.Error) {
	t.Helper()
	if e.Reason == nil || *e.Reason != "org_locked" || e.Hint == nil || *e.Hint != orgLockedHint ||
		!strings.HasPrefix(e.Message, policy.ErrLocked.Error()) {
		t.Errorf("error %+v, want the reason org_locked", e)
	}
}

func TestOrgPolicyNone(t *testing.T) {
	h := newHarness(t)
	var p api.OrgPolicy
	h.expect(http.StatusOK, "GET", "/v1/policy/org", nil, &p)
	if p.State != api.OrgPolicyStateNone || p.Dir != paths.OrgPolicyDir() || p.Rules != nil || p.Constraints != nil || p.Mode != nil {
		t.Errorf("policy %+v", p)
	}
	h.expect(http.StatusOK, "POST", "/v1/policy/org/reload", nil, &p, "Idempotency-Key", "reload-1")
	if p.State != api.OrgPolicyStateNone {
		t.Errorf("reload %+v", p)
	}
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.OrgPolicy == nil || info.OrgPolicy.State != api.OrgPolicyStateNone || info.OrgPolicy.Name != nil {
		t.Errorf("system info org policy %+v", info.OrgPolicy)
	}
}

func TestOrgPolicyActive(t *testing.T) {
	h, _ := orgHarness(t)
	var p api.OrgPolicy
	h.expect(http.StatusOK, "GET", "/v1/policy/org", nil, &p)
	if p.State != api.OrgPolicyStateActive || p.Dir != "/etc/sandpit/org-policy" || deref(p.Name) != "acme" || deref(p.Serial) != 3 ||
		deref(p.KeyId) != "0123456789abcdef" || p.Issued == nil || p.Expires == nil || p.Error != nil {
		t.Errorf("policy %+v", p)
	}
	if deref(p.Mode) != api.OrgPolicyModeClosed || deref(p.Preset) != api.Balanced || p.MaxPreset != nil ||
		deref(p.Approvals) != api.OrgSwitchOff || deref(p.DecisionHooks) != 1 {
		t.Errorf("policy %+v", p)
	}
	if p.Rules == nil || len(*p.Rules) != 2 {
		t.Fatalf("rules %+v", p.Rules)
	}
	for _, r := range *p.Rules {
		if !strings.HasPrefix(r.Id, "org-") || r.Source != api.PolicyRuleSourceOrg || r.Locked == nil || !*r.Locked {
			t.Errorf("rule %+v", r)
		}
	}
	c := p.Constraints
	if c == nil {
		t.Fatal("no constraints")
	}
	if deref(c.Backends)[0] != "gvisor" || len(deref(c.WorkspaceModes)) != 2 || deref(c.SshAgent) != api.OrgSwitchOff ||
		deref(c.BrowserShim) != api.OrgSwitchAllowed || deref(c.Docker) != api.OrgSwitchOff || deref(c.Plugins) != api.OrgSwitchOff ||
		deref(c.MirrorHostCredentials) != api.OrgSwitchOff || deref(c.Helpers)[0] != "vault" || deref(c.ImportEnv) != api.OrgSwitchOff ||
		deref(c.DeniedKitCapabilities)[0] != "host-port" || deref(c.Sinks)[0] != "siem" {
		t.Errorf("constraints %+v", c)
	}
	// kits.allowed: false is an empty list, not a missing one.
	if c.KitsAllowed == nil || len(*c.KitsAllowed) != 0 {
		t.Errorf("kits_allowed %v", c.KitsAllowed)
	}
	resp, body := h.do("GET", "/v1/policy/org", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"kits_allowed":[]`) {
		t.Errorf("body %s", body)
	}

	// The rule list shows the lock.
	var rules []api.PolicyRule
	h.expect(http.StatusOK, "GET", "/v1/policy/rules", nil, &rules)
	locked := 0
	for _, r := range rules {
		if r.Locked != nil && *r.Locked {
			locked++
		}
	}
	if locked != 2 {
		t.Errorf("rules %+v", rules)
	}

	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.OrgPolicy == nil || info.OrgPolicy.State != api.OrgPolicyStateActive || deref(info.OrgPolicy.Name) != "acme" {
		t.Errorf("system info org policy %+v", info.OrgPolicy)
	}
}

func TestOrgPolicyLocked(t *testing.T) {
	h, _ := orgHarness(t)
	// The removal of an organisation rule.
	expectOrgLocked(t, h.expectError(http.StatusForbidden, "forbidden", "DELETE", "/v1/policy/rules?id=org-deny", nil))
	// A preset that is not the forced preset.
	expectOrgLocked(t, h.expectError(http.StatusForbidden, "forbidden", "PUT", "/v1/policy", map[string]any{"default": "allow-all"}))
	// An allow rule for a host that the organisation denies, and for a
	// host that no organisation rule allows in the closed mode.
	for _, host := range []string{"denied.example", "other.example"} {
		expectOrgLocked(t, h.expectError(http.StatusForbidden, "forbidden", "POST", "/v1/policy/rules",
			map[string]any{"decision": "allow", "kind": "network", "hosts": []string{host}}))
	}
	// Approvals on, while the organisation policy turns them off. The
	// daemon changes no setting, not even the preset of the same request.
	expectOrgLocked(t, h.expectError(http.StatusForbidden, "forbidden", "PUT", "/v1/policy",
		map[string]any{"approvals": map[string]any{"enabled": true, "timeout_seconds": 45}, "default": "deny-all"}))
	var p api.Policy
	h.expect(http.StatusOK, "GET", "/v1/policy", nil, &p)
	if p.Approvals.Enabled || p.Approvals.TimeoutSeconds == 45 || p.Default != api.Preset(policy.PresetBalanced) {
		t.Errorf("policy after the refused change: %+v", p)
	}
	// The organisation rules are still there.
	if o := h.pol.Org(); o == nil || len(o.Rules) != 2 {
		t.Errorf("org %+v", o)
	}
	// Changes that the organisation policy allows.
	h.expect(http.StatusOK, "PUT", "/v1/policy", map[string]any{"default": "balanced"}, nil)
	h.expect(http.StatusOK, "PUT", "/v1/policy", map[string]any{"approvals": map[string]any{"enabled": false, "timeout_seconds": 45}}, &p)
	if p.Approvals.Enabled || p.Approvals.TimeoutSeconds != 45 {
		t.Errorf("approvals off: %+v", p.Approvals)
	}
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "deny", "kind": "network", "hosts": []string{"other.example"}}, nil)
	// Another error keeps its answer.
	e := h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/policy/rules?id=nope", nil)
	if e.Reason != nil {
		t.Errorf("reason %q", *e.Reason)
	}
}

func TestOrgPolicyCheck(t *testing.T) {
	h, _ := orgHarness(t)
	for _, tc := range []struct {
		host     string
		decision api.PolicyCheckResultDecision
		ruleID   string
	}{
		{"allowed.example", api.PolicyCheckResultDecisionAllow, "org-allow"},
		{"denied.example", api.PolicyCheckResultDecisionDeny, "org-deny"},
		{"other.example", api.PolicyCheckResultDecisionDeny, policy.RuleOrgNotAllowed},
	} {
		var res api.PolicyCheckResult
		h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": tc.host}, &res)
		if res.Decision != tc.decision || res.RuleId != tc.ruleID || res.Org == nil || !*res.Org {
			t.Errorf("check %s: %+v", tc.host, res)
		}
	}
	// With no organisation policy, a check does not come from it.
	h2 := newHarness(t)
	var res api.PolicyCheckResult
	h2.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "example.com"}, &res)
	if res.Org != nil {
		t.Errorf("check %+v", res)
	}
}

func TestOrgPolicyReload(t *testing.T) {
	h, org := orgHarness(t)
	org.next = &orgpolicy.Status{
		State: orgpolicy.StateInvalid, Dir: "/etc/sandpit/org-policy",
		Error: "the signature of the policy file is not valid",
	}
	var p api.OrgPolicy
	h.expect(http.StatusOK, "POST", "/v1/policy/org/reload", nil, &p, "Idempotency-Key", "reload-1")
	if p.State != api.OrgPolicyStateInvalid || deref(p.Error) == "" || p.Rules != nil || p.Constraints != nil || p.Mode != nil || p.Approvals != nil {
		t.Errorf("reload %+v", p)
	}
	// The same key gives the first answer and no second reload.
	h.expect(http.StatusOK, "POST", "/v1/policy/org/reload", nil, &p, "Idempotency-Key", "reload-1")
	org.mu.Lock()
	n := org.reloads
	org.mu.Unlock()
	if n != 1 {
		t.Errorf("reloads %d", n)
	}
	if !strings.Contains(h.logs.String(), "organisation policy reloaded") {
		t.Errorf("logs %s", h.logs.String())
	}
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.OrgPolicy == nil || info.OrgPolicy.State != api.OrgPolicyStateInvalid {
		t.Errorf("system info org policy %+v", info.OrgPolicy)
	}
}

func TestOrgRuleExtras(t *testing.T) {
	out := apiRule(policy.Rule{ID: "k1", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"x.example"}, Source: policy.SourceKit, KitPhase: policy.KitPhaseInstall})
	if out.KitPhase == nil || *out.KitPhase != api.PolicyRuleKitPhaseInstall || out.Locked != nil {
		t.Errorf("rule %+v", out)
	}
	out = apiRule(policy.Rule{ID: "org-1", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"x.example"}, Source: policy.SourceOrg, Locked: true})
	if out.KitPhase != nil || out.Locked == nil || !*out.Locked {
		t.Errorf("rule %+v", out)
	}
	b, err := json.Marshal(apiRule(policy.Rule{ID: "r1", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"x.example"}, Source: policy.SourceUser}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "kit_phase") || strings.Contains(string(b), "locked") {
		t.Errorf("rule %s", b)
	}
}

func TestOrgHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	rec.expect(t, "fillRuleExtras", func() {
		apiRule(policy.Rule{ID: "r1", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"example.com"}, Source: policy.SourceUser})
	})
	rec.expect(t, "fillPolicyCheckOrg", func() {
		h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "example.com"}, nil)
	})
	rec.expect(t, "refuseLocked", func() {
		h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/policy/rules?id=nope", nil)
	})
	rec.expectNot(t, "refuseLocked", func() {
		h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"example.com"}}, nil)
	})
	rec.expect(t, "fillSystemInfoOrg", func() {
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, nil)
	})
}
