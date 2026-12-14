package server

import (
	"net/http"
	"testing"

	"github.com/itbm/sandpit/internal/policy"
	"github.com/itbm/sandpit/pkg/api"
)

func TestOrgStub(t *testing.T) {
	expectStubs(t, "Organisation policy", []stubRoute{
		{"GET", "/v1/policy/org", nil},
		{"POST", "/v1/policy/org/reload", nil},
	})
}

func TestOrgHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	rec.expect(t, "fillRuleExtras", func() {
		out := apiRule(policy.Rule{ID: "r1", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"example.com"}, Source: policy.SourceUser})
		if out.KitPhase != nil || out.Locked != nil || out.Id != "r1" {
			t.Errorf("rule %+v", out)
		}
	})
	rec.expect(t, "fillPolicyCheckOrg", func() {
		var res api.PolicyCheckResult
		h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "example.com"}, &res)
		if res.Org != nil || res.Host != "example.com" {
			t.Errorf("check %+v", res)
		}
	})
	// A change that fails gives the same error as before.
	rec.expect(t, "refuseLocked", func() {
		h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/policy/rules?id=nope", nil)
	})
	var rule api.PolicyRule
	rec.expectNot(t, "refuseLocked", func() {
		h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"example.com"}}, &rule)
	})
	rec.expect(t, "refuseLocked", func() {
		e := h.expectError(http.StatusConflict, "conflict", "POST", "/v1/policy/rules", map[string]any{"decision": "deny", "kind": "network", "hosts": []string{"example.com"}})
		if e.Reason != nil {
			t.Errorf("reason %q", *e.Reason)
		}
	})
	rec.expect(t, "fillSystemInfoOrg", func() {
		var info api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
		if info.OrgPolicy != nil {
			t.Errorf("system info org policy %+v", info.OrgPolicy)
		}
	})
}
