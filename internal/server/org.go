package server

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The organisation policy.
//
// GET /v1/policy/org shows the state of the signed bundle, its locked
// rules and its limits. POST /v1/policy/org/reload reads the bundle again,
// as SIGHUP does. A change of the policy that the organisation policy does
// not allow answers 403 with the reason org_locked. With no Options.Org,
// the state is none.

// orgLockedHint is the hint of a change that the organisation policy does
// not allow.
const orgLockedHint = "Ask your administrator. Run: sandpit policy org show"

// OrgPolicy is the organisation policy of the daemon (Options.Org).
type OrgPolicy interface {
	// Current returns the bundle and the state that the daemon applies.
	// The bundle is nil when the state is not orgpolicy.StateActive.
	Current() (*orgpolicy.Bundle, orgpolicy.Status)
	// Reload reads the bundle again, applies it and returns the result.
	Reload() (*orgpolicy.Bundle, orgpolicy.Status)
}

// GetOrgPolicy implements api.ServerInterface.
func (s *server) GetOrgPolicy(w http.ResponseWriter, _ *http.Request) {
	var b *orgpolicy.Bundle
	var st orgpolicy.Status
	if s.opts.Org != nil {
		b, st = s.opts.Org.Current()
	}
	writeJSON(w, http.StatusOK, s.apiOrgPolicy(b, st))
}

// ReloadOrgPolicy implements api.ServerInterface.
func (s *server) ReloadOrgPolicy(w http.ResponseWriter, _ *http.Request, _ api.ReloadOrgPolicyParams) {
	var b *orgpolicy.Bundle
	var st orgpolicy.Status
	if s.opts.Org != nil {
		b, st = s.opts.Org.Reload()
		s.log.Info("organisation policy reloaded", "state", string(st.State), "name", st.Name, "serial", st.Serial)
	}
	writeJSON(w, http.StatusOK, s.apiOrgPolicy(b, st))
}

// apiOrgPolicy converts a state of the organisation policy to the API
// model. Only an active bundle has rules, presets and limits: a bundle
// that is not valid or expired refuses all.
func (s *server) apiOrgPolicy(b *orgpolicy.Bundle, st orgpolicy.Status) api.OrgPolicy {
	if st.State == "" {
		st.State = orgpolicy.StateNone
	}
	if st.Dir == "" {
		st.Dir = paths.OrgPolicyDir()
	}
	out := api.OrgPolicy{
		State:   api.OrgPolicyState(st.State),
		Dir:     st.Dir,
		Name:    ptrIf(st.Name),
		Serial:  ptrIf(st.Serial),
		Issued:  timePtr(st.Issued),
		Expires: timePtr(st.Expires),
		KeyId:   ptrIf(st.KeyID),
		Error:   ptrIf(st.Error),
	}
	if st.State != orgpolicy.StateActive || b == nil {
		return out
	}
	n := b.Doc.Network
	mode := api.OrgPolicyModeClosed
	if n.Mode == orgpolicy.ModeOpen {
		mode = api.OrgPolicyModeOpen
	}
	out.Mode = &mode
	if n.Preset != "" {
		out.Preset = ptr(api.Preset(n.Preset))
	}
	if n.MaxPreset != "" {
		out.MaxPreset = ptr(api.Preset(n.MaxPreset))
	}
	out.Approvals = apiOrgSwitch(n.Approvals)
	out.DecisionHooks = ptr(len(n.DecisionHooks))
	// The rules as the policy engine has them: with their IDs, as GET
	// /v1/policy/rules shows them.
	rules := []api.PolicyRule{}
	if s.opts.Policy != nil {
		if o := s.opts.Policy.Org(); o != nil && o.State == policy.OrgActive {
			for _, r := range o.Rules {
				rules = append(rules, apiRule(r))
			}
		}
	}
	out.Rules = &rules
	out.Constraints = apiOrgConstraints(b.Constraints())
	return out
}

// apiOrgSwitch converts a switch of the organisation policy.
func apiOrgSwitch(sw orgpolicy.Switch) *api.OrgSwitch {
	v := api.OrgSwitchAllowed
	if !sw.Allowed() {
		v = api.OrgSwitchOff
	}
	return &v
}

// apiOrgConstraints converts the limits of an active bundle. A list that is
// not there means no limit. An empty kits_allowed list means that no kit is
// allowed.
func apiOrgConstraints(c *orgpolicy.Constraints) *api.OrgConstraints {
	if c == nil {
		return nil
	}
	out := &api.OrgConstraints{
		Backends:              slicePtr(c.Backends),
		WorkspaceModes:        slicePtr(c.WorkspaceModes),
		SshAgent:              apiOrgSwitch(c.SSHAgent),
		BrowserShim:           apiOrgSwitch(c.BrowserShim),
		Docker:                apiOrgSwitch(c.Docker),
		Plugins:               apiOrgSwitch(c.Plugins),
		Display:               apiOrgSwitch(c.Display),
		MirrorHostCredentials: apiOrgSwitch(c.MirrorHostCredentials),
		Helpers:               slicePtr(c.Helpers),
		ImportEnv:             apiOrgSwitch(c.ImportEnv),
		KitsAllowed:           slicePtr(c.KitsAllowed),
		DeniedKitCapabilities: slicePtr(c.DeniedKitCapabilities),
		SignedImages:          slicePtr(c.SignedImages()),
		Sinks:                 slicePtr(c.SinkNames()),
	}
	if c.NoKits {
		out.KitsAllowed = &[]string{}
	}
	return out
}

// fillRuleExtras sets the kit phase and the lock of a rule. apiRule calls
// it.
func fillRuleExtras(out *api.PolicyRule, r policy.Rule) {
	traceHook("fillRuleExtras")
	if p := r.KitPhase.String(); p != "" {
		out.KitPhase = ptr(api.PolicyRuleKitPhase(p))
	}
	if r.Locked {
		out.Locked = ptr(true)
	}
}

// fillPolicyCheckOrg tells if the organisation policy made the decision of
// a policy check. CheckPolicy calls it.
func (s *server) fillPolicyCheckOrg(out *api.PolicyCheckResult, d policy.Decision) {
	traceHook("fillPolicyCheckOrg")
	if d.FromOrg() {
		out.Org = ptr(true)
	}
}

// refuseLocked returns the answer for a policy change that the
// organisation policy does not allow (policy.ErrLocked): 403 with the
// reason org_locked. It returns nil for another error. The policy
// endpoints call it when a change fails.
func (s *server) refuseLocked(err error) *apiError {
	traceHook("refuseLocked")
	if !errors.Is(err, policy.ErrLocked) {
		return nil
	}
	return forbidden("%s", err.Error()).withReason("org_locked").withHint(orgLockedHint)
}

// refuseApprovalsOn returns the answer for a policy change that turns
// approvals on while the active organisation policy turns them off: 403
// with the reason org_locked. The setting would have no effect. It returns
// nil for another change. UpdatePolicy calls it before it changes a
// setting.
func (s *server) refuseApprovalsOn(a *api.ApprovalSettings) *apiError {
	if a == nil || !a.Enabled || s.opts.Policy == nil {
		return nil
	}
	o := s.opts.Policy.Org()
	if o == nil || o.State != policy.OrgActive || o.Approvals != policy.OrgApprovalsOff {
		return nil
	}
	return s.refuseLocked(fmt.Errorf("%w: the organisation policy turns approvals off", policy.ErrLocked))
}

// fillSystemInfoOrg sets the state and the name of the organisation policy
// in the system information. GetSystemInfo calls it.
func (s *server) fillSystemInfoOrg(info *api.SystemInfo) {
	traceHook("fillSystemInfoOrg")
	st := orgpolicy.Status{State: orgpolicy.StateNone}
	if s.opts.Org != nil {
		_, st = s.opts.Org.Current()
		if st.State == "" {
			st.State = orgpolicy.StateNone
		}
	}
	info.OrgPolicy = &api.SystemOrgPolicyInfo{State: api.OrgPolicyState(st.State), Name: ptrIf(st.Name)}
}
