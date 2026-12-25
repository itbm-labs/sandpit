package sandbox

import (
	"strings"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// maxCreateRules is the largest number of network rules of one create
// request.
const maxCreateRules = 128

// createRules returns the network rules of a create request: one rule for
// each host pattern, so that the user can remove each one. The policy
// engine checks the patterns when the manager adds the rules.
func createRules(allow, deny []string) ([]policy.Rule, *Error) {
	if n := len(allow) + len(deny); n > maxCreateRules {
		return nil, errInvalid("Add the other rules with sandpit policy allow or sandpit policy deny.",
			"too many network rules: %d (the limit is %d)", n, maxCreateRules)
	}
	var out []policy.Rule
	for _, l := range []struct {
		action policy.Action
		hosts  []string
	}{{policy.Deny, deny}, {policy.Allow, allow}} {
		for _, h := range l.hosts {
			h = strings.TrimSpace(h)
			if _, err := policy.ParsePattern(h); err != nil {
				return nil, errInvalid("Use a host pattern, for example api.example.com, *.example.com or 10.1.2.3:22.",
					"bad host pattern %q: %s", cleanText(h, 256), cleanText(err.Error(), maxErrText))
			}
			out = append(out, policy.Rule{Action: l.action, Kind: policy.KindNetwork, Hosts: []string{h}, Source: policy.SourceUser})
		}
	}
	return out, nil
}

// addCreateRules adds the network rules of a create request to the policy,
// with the scope of the sandbox name. A rule that the scope has already
// stays one rule. The rules are in place before the sandbox starts, so its
// first connection obeys them. When a rule fails, no rule of the call stays.
// undo removes the rules that the call added.
func (m *manager) addCreateRules(name string, rules []policy.Rule) (undo func(), _ *Error) {
	undo = func() {}
	if len(rules) == 0 {
		return undo, nil
	}
	if m.pol == nil {
		return undo, newError(CodeUnavailable, "", "the daemon has no network policy, so it cannot add network rules")
	}
	have := map[string]bool{}
	for _, r := range m.pol.Rules(name, false) {
		have[r.ID] = true
	}
	var added []string
	undo = func() {
		for _, id := range added {
			if err := m.pol.RemoveRule(id); err != nil {
				m.log.Warn("cannot remove a network rule of a create that failed", "sandbox", name, "rule", id, "err", err)
			}
		}
	}
	for _, r := range rules {
		r.Sandbox = name
		got, err := m.pol.AddRule(r)
		if err != nil {
			undo()
			return func() {}, asError(err, CodeInternal)
		}
		if !have[got.ID] {
			have[got.ID] = true
			added = append(added, got.ID)
			m.log.Info("network rule added", "sandbox", name, "id", got.ID, "decision", string(got.Action))
		}
	}
	return undo, nil
}
