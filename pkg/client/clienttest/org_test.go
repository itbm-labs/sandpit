package clienttest

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// expectOrgLocked checks that err is the 403 org_locked answer.
func expectOrgLocked(t *testing.T, err error) {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v, want a *client.Error", err)
	}
	if e.Status != http.StatusForbidden || e.Code != "forbidden" || e.Reason != "org_locked" || e.Hint != fakeOrgHint {
		t.Errorf("error %+v, want 403 forbidden org_locked", e)
	}
}

// activeOrgPolicy is an active policy in the closed mode with a forced
// preset, an allow rule and a deny rule.
func activeOrgPolicy() api.OrgPolicy {
	mode := api.OrgPolicyModeClosed
	preset := api.Balanced
	off := api.OrgSwitchOff
	return api.OrgPolicy{
		State:  api.OrgPolicyStateActive,
		Name:   ptr("acme"),
		Serial: ptr(int64(7)),
		Mode:   &mode,
		Preset: &preset,
		Rules: &[]api.PolicyRule{
			{Id: "org-allow", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"allowed.example"}},
			{Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"denied.example"}},
		},
		Constraints: &api.OrgConstraints{Docker: &off, Backends: &[]string{"gvisor"}},
	}
}

func TestOrgPolicyNone(t *testing.T) {
	c, _ := newStubClient(t)
	ctx := context.Background()
	p, err := c.OrgPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != api.OrgPolicyStateNone || p.Dir != fakeOrgDir || p.Rules != nil {
		t.Errorf("policy %+v", p)
	}
	info, err := c.SystemInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.OrgPolicy == nil || info.OrgPolicy.State != api.OrgPolicyStateNone {
		t.Errorf("system info org policy %+v", info.OrgPolicy)
	}
	// With no organisation policy, nothing is locked.
	if _, err := c.UpdatePolicy(ctx, api.PolicyUpdate{Default: ptr(api.AllowAll)}); err != nil {
		t.Errorf("update: %v", err)
	}
	r, err := c.ReloadOrgPolicy(ctx)
	if err != nil || r.State != api.OrgPolicyStateNone {
		t.Errorf("reload %+v, %v", r, err)
	}
}

func TestOrgPolicyActive(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	srv.Rules = append(srv.Rules, api.PolicyRule{Id: "r-user", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"allowed.example"}, Source: api.PolicyRuleSourceUser})
	srv.SetOrgPolicy(activeOrgPolicy())

	p, err := c.OrgPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != api.OrgPolicyStateActive || deref(p.Name) != "acme" || p.Rules == nil || len(*p.Rules) != 2 {
		t.Fatalf("policy %+v", p)
	}
	for _, r := range *p.Rules {
		if r.Id == "" || r.Source != api.PolicyRuleSourceOrg || r.Locked == nil || !*r.Locked {
			t.Errorf("rule %+v", r)
		}
	}
	if p.Constraints == nil || deref(p.Constraints.Docker) != api.OrgSwitchOff {
		t.Errorf("constraints %+v", p.Constraints)
	}

	// The organisation rules come first.
	rules, err := c.ListPolicyRules(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 3 || rules[0].Id != "org-allow" || rules[2].Id != "r-user" {
		t.Errorf("rules %+v", rules)
	}
	denyID := rules[1].Id

	// Locked changes.
	expectOrgLocked(t, c.DeletePolicyRules(ctx, api.DeletePolicyRulesParams{Id: &denyID}))
	_, err = c.UpdatePolicy(ctx, api.PolicyUpdate{Default: ptr(api.AllowAll)})
	expectOrgLocked(t, err)
	_, err = c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"denied.example"}})
	expectOrgLocked(t, err)
	_, err = c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"other.example"}})
	expectOrgLocked(t, err)

	// Changes that the organisation policy allows.
	if _, err := c.UpdatePolicy(ctx, api.PolicyUpdate{Default: ptr(api.Balanced)}); err != nil {
		t.Errorf("forced preset: %v", err)
	}
	if _, err := c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"other.example"}}); err != nil {
		t.Errorf("deny rule: %v", err)
	}
	if _, err := c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"*.example"}}); err != nil {
		t.Errorf("wildcard allow rule: %v", err)
	}
	if err := c.DeletePolicyRules(ctx, api.DeletePolicyRulesParams{Id: ptr("r-user")}); err != nil {
		t.Errorf("remove a user rule: %v", err)
	}

	// Checks.
	for _, tc := range []struct {
		host     string
		decision api.PolicyCheckResultDecision
		ruleID   string
	}{
		{"allowed.example", api.PolicyCheckResultDecisionAllow, "org-allow"},
		{"denied.example", api.PolicyCheckResultDecisionDeny, denyID},
		{"other.example", api.PolicyCheckResultDecisionDeny, "org:not-allowed"},
	} {
		res, err := c.CheckPolicy(ctx, api.PolicyCheckRequest{Host: ptr(tc.host)})
		if err != nil {
			t.Fatal(err)
		}
		if res.Decision != tc.decision || res.RuleId != tc.ruleID || res.Org == nil || !*res.Org {
			t.Errorf("check %s: %+v", tc.host, res)
		}
	}

	info, err := c.SystemInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.OrgPolicy == nil || info.OrgPolicy.State != api.OrgPolicyStateActive || deref(info.OrgPolicy.Name) != "acme" {
		t.Errorf("system info org policy %+v", info.OrgPolicy)
	}
}

func TestOrgPolicyMaxPreset(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	mode := api.OrgPolicyModeOpen
	srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateActive, Mode: &mode, MaxPreset: ptr(api.Balanced)})
	_, err := c.UpdatePolicy(ctx, api.PolicyUpdate{Default: ptr(api.AllowAll)})
	expectOrgLocked(t, err)
	if _, err := c.UpdatePolicy(ctx, api.PolicyUpdate{Default: ptr(api.DenyAll)}); err != nil {
		t.Errorf("narrower preset: %v", err)
	}
	// The open mode lets local allow rules add hosts.
	if _, err := c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"other.example"}}); err != nil {
		t.Errorf("allow rule: %v", err)
	}
	res, err := c.CheckPolicy(ctx, api.PolicyCheckRequest{Host: ptr("other.example")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Decision != api.PolicyCheckResultDecisionAllow || res.Org != nil {
		t.Errorf("check %+v", res)
	}
}

func TestOrgPolicyReloadFailsClosed(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.SetOrgPolicy(activeOrgPolicy())
	srv.SetOrgPolicyOnReload(api.OrgPolicy{
		State:  api.OrgPolicyStateExpired,
		Name:   ptr("acme"),
		Serial: ptr(int64(7)),
		Error:  ptr("the bundle expired"),
		Rules:  &[]api.PolicyRule{{Id: "x", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"x.example"}}},
	})
	p, err := c.ReloadOrgPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != api.OrgPolicyStateExpired || p.Rules != nil || p.Constraints != nil || deref(p.Error) == "" {
		t.Errorf("reload %+v", p)
	}
	if n := srv.OrgPolicyReloads(); n != 1 {
		t.Errorf("reloads %d", n)
	}
	// The organisation rules are gone, and each check is a deny.
	rules, err := c.ListPolicyRules(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 0 {
		t.Errorf("rules %+v", rules)
	}
	res, err := c.CheckPolicy(ctx, api.PolicyCheckRequest{Host: ptr("allowed.example")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Decision != api.PolicyCheckResultDecisionDeny || res.RuleId != "org:invalid" || res.Org == nil {
		t.Errorf("check %+v", res)
	}
	info, err := c.SystemInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.OrgPolicy == nil || info.OrgPolicy.State != api.OrgPolicyStateExpired {
		t.Errorf("system info org policy %+v", info.OrgPolicy)
	}
	// A second reload keeps the state.
	if p, err := c.ReloadOrgPolicy(ctx); err != nil || p.State != api.OrgPolicyStateExpired {
		t.Errorf("second reload %+v, %v", p, err)
	}
}

// TestOrgPolicyInfoKept checks that a test can still set the organisation
// policy of the system information directly.
func TestOrgPolicyInfoKept(t *testing.T) {
	c, srv := newStubClient(t)
	srv.Info.OrgPolicy = &api.SystemOrgPolicyInfo{State: api.OrgPolicyStateInvalid}
	info, err := c.SystemInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.OrgPolicy == nil || info.OrgPolicy.State != api.OrgPolicyStateInvalid {
		t.Errorf("system info org policy %+v", info.OrgPolicy)
	}
}
