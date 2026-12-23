package clienttest

import (
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The organisation policy. The fake keeps the policy in memory, and it
// does not read or check a bundle. These are its rules:
//
//   - With no SetOrgPolicy, the state is none, as on a host with no
//     organisation policy.
//   - SetOrgPolicy installs a policy. When the state is active, the rules
//     of the policy come first in the policy rules, with the source org and
//     the lock.
//   - POST /v1/policy/org/reload installs the policy of
//     SetOrgPolicyOnReload, when a test set one, and returns the current
//     policy.
//   - A change that the organisation policy does not allow answers 403
//     forbidden with the reason org_locked, as in the daemon: the removal
//     of a locked rule, a preset that is not the forced preset or that is
//     wider than the maximum preset, and an allow rule for a host that an
//     organisation rule denies or, in the closed mode, that no organisation
//     rule allows. The fake compares host names as text. Unlike the
//     daemon, it also refuses the removal of all global rules while the
//     policy has locked rules.
//   - A policy check while the state is invalid or expired is a deny with
//     the rule ID org:invalid. In the closed mode, a host that no
//     organisation rule allows is a deny with the rule ID org:not-allowed.

const (
	// fakeOrgDir is the folder of the bundle when the policy names none.
	fakeOrgDir = "/etc/sandpit/org-policy"
	// fakeOrgHint is the hint of each refusal.
	fakeOrgHint = "Ask your administrator. Run: sandpit policy org show"
	// fakeOrgLocked starts the message of each refusal, as
	// policy.ErrLocked does in the daemon.
	fakeOrgLocked = "locked by the organisation policy"
)

// orgFakeState is the organisation policy of one fake daemon. s.mu guards
// it.
type orgFakeState struct {
	// policy is the current policy. Its state is never empty.
	policy api.OrgPolicy
	// next is the policy that the next reload installs, or nil.
	next *api.OrgPolicy
	// reloads counts the requests of POST /v1/policy/org/reload.
	reloads int
}

// orgFakeStates holds the organisation policy of each fake daemon. Server
// has no field for it, so the fake keeps it here. A weak pointer is the
// key, so the data goes away with the server.
var orgFakeStates struct {
	mu sync.Mutex
	m  map[weak.Pointer[Server]]*orgFakeState
}

// orgState returns the organisation policy of s. It makes the data on the
// first call.
func (s *Server) orgState() *orgFakeState {
	wp := weak.Make(s)
	orgFakeStates.mu.Lock()
	defer orgFakeStates.mu.Unlock()
	if st := orgFakeStates.m[wp]; st != nil {
		return st
	}
	if orgFakeStates.m == nil {
		orgFakeStates.m = map[weak.Pointer[Server]]*orgFakeState{}
	}
	st := &orgFakeState{policy: api.OrgPolicy{State: api.OrgPolicyStateNone, Dir: fakeOrgDir}}
	orgFakeStates.m[wp] = st
	runtime.AddCleanup(s, func(wp weak.Pointer[Server]) {
		orgFakeStates.mu.Lock()
		delete(orgFakeStates.m, wp)
		orgFakeStates.mu.Unlock()
	}, wp)
	return st
}

// SetOrgPolicy installs the organisation policy p. An empty state is none,
// and an empty folder is /etc/sandpit/org-policy. A rule with no ID gets
// one. Do not call it between Lock and Unlock.
func (s *Server) SetOrgPolicy(p api.OrgPolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installOrgLocked(p)
}

// SetOrgPolicyOnReload sets the policy that the next POST
// /v1/policy/org/reload installs, as when an administrator puts a new
// bundle on the host. Do not call it between Lock and Unlock.
func (s *Server) SetOrgPolicyOnReload(p api.OrgPolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orgState().next = &p
}

// OrgPolicyReloads returns the number of requests of POST
// /v1/policy/org/reload. Do not call it between Lock and Unlock.
func (s *Server) OrgPolicyReloads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.orgState().reloads
}

// installOrgLocked installs p and replaces the organisation rules in
// s.Rules. The caller holds s.mu.
func (s *Server) installOrgLocked(p api.OrgPolicy) {
	if p.State == "" {
		p.State = api.OrgPolicyStateNone
	}
	if p.Dir == "" {
		p.Dir = fakeOrgDir
	}
	var rules []api.PolicyRule
	if p.State == api.OrgPolicyStateActive && p.Rules != nil {
		for _, r := range *p.Rules {
			if r.Id == "" {
				r.Id = s.nextID("o-")
			}
			r.Source = api.PolicyRuleSourceOrg
			r.Sandbox = nil
			r.Locked = ptr(true)
			r.Hosts = slices.Clone(r.Hosts)
			rules = append(rules, r)
		}
	}
	if p.State == api.OrgPolicyStateActive {
		c := slices.Clone(rules)
		if c == nil {
			c = []api.PolicyRule{}
		}
		p.Rules = &c
	} else {
		// Only an active policy has rules, presets and limits.
		p.Rules, p.Constraints, p.Mode, p.Preset, p.MaxPreset, p.Approvals, p.DecisionHooks = nil, nil, nil, nil, nil, nil, nil
	}
	s.Rules = slices.DeleteFunc(s.Rules, func(r api.PolicyRule) bool { return r.Source == api.PolicyRuleSourceOrg })
	s.Rules = append(rules, s.Rules...)
	s.orgState().policy = p
}

// GetOrgPolicy implements api.ServerInterface.
func (s *Server) GetOrgPolicy(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.orgState().policy)
}

// ReloadOrgPolicy implements api.ServerInterface.
func (s *Server) ReloadOrgPolicy(w http.ResponseWriter, _ *http.Request, _ api.ReloadOrgPolicyParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.orgState()
	st.reloads++
	if st.next != nil {
		p := *st.next
		st.next = nil
		s.installOrgLocked(p)
	}
	writeJSON(w, http.StatusOK, st.policy)
}

// policyChange is a change of the policy that refuseLocked checks. One
// field is set.
type policyChange struct {
	// Update is the body of PUT /v1/policy.
	Update *api.PolicyUpdate
	// Add is the rule that POST /v1/policy/rules adds.
	Add *api.PolicyRule
	// Remove holds the rules that DELETE /v1/policy/rules removes.
	Remove []api.PolicyRule
}

// refuseLocked returns the answer for a policy change that the
// organisation policy does not allow, or nil. The policy endpoints call it
// with s.mu held, before they change anything.
func (s *Server) refuseLocked(c policyChange) *api.Error {
	p := s.orgState().policy
	for _, r := range c.Remove {
		if r.Source == api.PolicyRuleSourceOrg || (r.Locked != nil && *r.Locked) {
			return orgLocked("rule %s comes from the organisation policy, and only an administrator can change it", r.Id)
		}
	}
	if p.State != api.OrgPolicyStateActive {
		return nil
	}
	if u := c.Update; u != nil && u.Default != nil {
		if p.Preset != nil && *u.Default != *p.Preset {
			return orgLocked("the organisation policy sets the preset %s", *p.Preset)
		}
		if p.MaxPreset != nil && fakePresetRank(*u.Default) > fakePresetRank(*p.MaxPreset) {
			return orgLocked("the organisation policy allows presets up to %s, and %s allows more", *p.MaxPreset, *u.Default)
		}
	}
	if a := c.Add; a != nil && a.Decision == api.RuleDecisionAllow {
		for _, h := range a.Hosts {
			if r := orgRuleFor(p, h, api.RuleDecisionDeny); r != nil {
				return orgLocked("rule %s of the organisation policy denies %s, so a local rule cannot allow it", r.Id, h)
			}
			if orgClosed(p) && !strings.Contains(h, "*") && orgRuleFor(p, h, api.RuleDecisionAllow) == nil {
				return orgLocked("the organisation policy allows only the destinations that its rules allow, and no rule of it allows %s", h)
			}
		}
	}
	return nil
}

// orgLocked returns the 403 answer of a change that the organisation
// policy does not allow.
func orgLocked(format string, args ...any) *api.Error {
	reason, hint := "org_locked", fakeOrgHint
	return &api.Error{
		Code:    "forbidden",
		Message: fakeOrgLocked + ": " + fmt.Sprintf(format, args...),
		Hint:    &hint,
		Reason:  &reason,
	}
}

// fakePresetRank orders the presets from the narrowest to the widest.
func fakePresetRank(p api.Preset) int {
	switch p {
	case api.DenyAll:
		return 0
	case api.Balanced:
		return 1
	case api.AllowAll:
		return 2
	}
	return -1
}

// orgClosed tells if p uses the closed mode. A policy with no mode uses
// it.
func orgClosed(p api.OrgPolicy) bool {
	return p.Mode == nil || *p.Mode == api.OrgPolicyModeClosed
}

// orgRuleFor returns the network rule of p with the decision d that names
// host, or nil.
func orgRuleFor(p api.OrgPolicy, host string, d api.RuleDecision) *api.PolicyRule {
	if p.Rules == nil {
		return nil
	}
	for i, r := range *p.Rules {
		if r.Decision == d && r.Kind == api.Network && slices.Contains(r.Hosts, host) {
			return &(*p.Rules)[i]
		}
	}
	return nil
}

// fillPolicyCheckOrg applies the organisation policy to a policy check.
// CheckPolicy calls it with s.mu held.
func (s *Server) fillPolicyCheckOrg(res *api.PolicyCheckResult) {
	p := s.orgState().policy
	switch p.State {
	case api.OrgPolicyStateInvalid, api.OrgPolicyStateExpired:
		res.Decision = api.PolicyCheckResultDecisionDeny
		res.RuleId = "org:invalid"
		res.Reason = "The organisation policy is not valid or expired, so Sandpit denies all traffic."
		res.Rule = nil
		res.Org = ptr(true)
		return
	case api.OrgPolicyStateActive:
	default:
		return
	}
	// A deny rule of the organisation always wins.
	if r := orgRuleFor(p, res.Host, api.RuleDecisionDeny); r != nil {
		rl := *r
		res.Decision = api.PolicyCheckResultDecisionDeny
		res.RuleId, res.Rule, res.Reason = rl.Id, &rl, "a rule of the organisation policy denies the host"
	} else if orgClosed(p) && orgRuleFor(p, res.Host, api.RuleDecisionAllow) == nil {
		res.Decision = api.PolicyCheckResultDecisionDeny
		res.RuleId, res.Rule = "org:not-allowed", nil
		res.Reason = "The organisation policy allows only the destinations that its rules allow."
	}
	if (res.Rule != nil && res.Rule.Source == api.PolicyRuleSourceOrg) || strings.HasPrefix(res.RuleId, "org:") {
		res.Org = ptr(true)
	}
}

// fillSystemInfoOrg sets the state and the name of the organisation policy
// in the system information. GetSystemInfo calls it with s.mu held. While
// the state is none, it keeps an OrgPolicy that Info has.
func (s *Server) fillSystemInfoOrg(info *api.SystemInfo) {
	p := s.orgState().policy
	if p.State == api.OrgPolicyStateNone && info.OrgPolicy != nil {
		return
	}
	info.OrgPolicy = &api.SystemOrgPolicyInfo{State: p.State, Name: p.Name}
}
