package policy

import (
	"context"
	"testing"
)

// TestAddedKitRules checks the kit rules of mixin kits on a built-in agent:
// the preset and the template rules of the agent stay.
func TestAddedKitRules(t *testing.T) {
	install := []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"dl.example.com"}}}
	runtime := []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"tool.example.com", "read.example.com"}},
		{Action: Allow, Kind: KindHTTP, Hosts: []string{"read.example.com"}, Methods: []string{"GET"}},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"bad.example.com"}},
	}
	for _, tc := range []struct {
		name, policy string
		approvals    bool
		phase        KitPhase
		req          Request
		want         Action
		rule         string // "" for any
		dns          bool
	}{
		{"the runtime rule allows", "default: balanced", false, KitPhaseRuntime, kitConn("tool.example.com", 443), Allow, "", true},
		{"the install rule is not active", "default: balanced", false, KitPhaseRuntime, kitConn("dl.example.com", 443), Deny, RulePresetDefault, false},
		{"the balanced preset stays", "default: balanced", false, KitPhaseRuntime, kitConn("registry.npmjs.org", 443), Allow, "", true},
		{"the agent rule stays", "default: balanced", false, KitPhaseRuntime, kitConn("api.agent.example", 443), Allow, "", true},
		{"no rule", "default: balanced", false, KitPhaseRuntime, kitConn("other.example.net", 443), Deny, RulePresetDefault, false},
		{"no rule with approvals", "default: balanced", true, KitPhaseRuntime, kitConn("other.example.net", 443), Ask, RulePresetDefault, true},
		{"no question in the install phase", "default: balanced", true, KitPhaseInstall, kitConn("other.example.net", 443), Deny, RulePresetDefault, true},
		{"the kit deny rule wins", "default: allow-all", false, KitPhaseRuntime, kitConn("bad.example.com", 443), Deny, "", false},
		{"allow-all stays", "default: allow-all", false, KitPhaseRuntime, kitConn("other.example.net", 443), Allow, RulePresetAllowAll, true},
		{"a bounded rule allows", "default: balanced", false, KitPhaseRuntime, kitHTTP("read.example.com", 443, "GET", "/"), Allow, "", true},
		{"a bounded rule refuses", "default: balanced", false, KitPhaseRuntime, kitHTTP("read.example.com", 443, "POST", "/"), Deny, RuleHTTPNarrowed, true},
		{"allow-all opens a bounded host", "default: allow-all", false, KitPhaseRuntime, kitHTTP("read.example.com", 443, "POST", "/"), Allow, RulePresetAllowAll, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEngine(t, tc.policy+"\n", Options{Approvals: func() bool { return tc.approvals }})
			if err := e.SetTemplateRules(kitBox, []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.agent.example:443"}}}); err != nil {
				t.Fatal(err)
			}
			if err := e.AddKitRules(kitBox, install, runtime); err != nil {
				t.Fatal(err)
			}
			if err := e.SetKitPhase(kitBox, tc.phase); err != nil {
				t.Fatal(err)
			}
			tc.req.Sandbox = kitBox
			d := e.Decide(context.Background(), tc.req)
			if d.Action != tc.want || tc.rule != "" && d.RuleID != tc.rule {
				t.Errorf("decision %s by %s (%s), want %s by %s", d.Action, d.RuleID, d.Reason, tc.want, tc.rule)
			}
			if got := e.DecideDNS(context.Background(), kitBox, tc.req.Host).Allowed; got != tc.dns {
				t.Errorf("DNS allowed = %v, want %v", got, tc.dns)
			}
		})
	}
}

// TestAddedKitRulesList checks that Rules shows the preset with added kit
// rules, and not with a kit network policy.
func TestAddedKitRulesList(t *testing.T) {
	e := newTestEngine(t, "default: allow-all\n", Options{})
	has := func(id string) bool {
		for _, r := range e.Rules(kitBox, true) {
			if r.ID == id {
				return true
			}
		}
		return false
	}
	if err := e.SetKitRules(kitBox, nil, nil); err != nil {
		t.Fatal(err)
	}
	if has(RulePresetAllowAll) {
		t.Error("a kit network policy shows the preset")
	}
	if err := e.AddKitRules(kitBox, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !has(RulePresetAllowAll) {
		t.Error("added kit rules hide the preset")
	}
}
