package server

import (
	"net/http"

	"github.com/itbm/sandpit/internal/policy"
	"github.com/itbm/sandpit/pkg/api"
)

// The organisation policy. It is not available yet, so each endpoint
// answers 501 not_implemented, and the hooks change nothing.

// OrgPolicy is the organisation policy (Options.Org).
type OrgPolicy interface{}

// GetOrgPolicy implements api.ServerInterface.
func (s *server) GetOrgPolicy(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Organisation policy", 4))
}

// ReloadOrgPolicy implements api.ServerInterface.
func (s *server) ReloadOrgPolicy(w http.ResponseWriter, r *http.Request, _ api.ReloadOrgPolicyParams) {
	s.writeError(w, r, phaseError("Organisation policy", 4))
}

// fillRuleExtras sets the kit phase and the lock of a rule. apiRule
// calls it. It changes nothing yet.
func fillRuleExtras(_ *api.PolicyRule, _ policy.Rule) {
	traceHook("fillRuleExtras")
}

// fillPolicyCheckOrg sets the organisation part of a policy check.
// CheckPolicy calls it. It changes nothing yet.
func (s *server) fillPolicyCheckOrg(_ *api.PolicyCheckResult, _ policy.Decision) {
	traceHook("fillPolicyCheckOrg")
}

// refuseLocked returns the answer for a policy change that the
// organisation policy does not allow, or nil for another error. The
// policy endpoints call it when a change fails. It returns nil yet.
func (s *server) refuseLocked(_ error) *apiError {
	traceHook("refuseLocked")
	return nil
}

// fillSystemInfoOrg sets the organisation policy of the system
// information. GetSystemInfo calls it. It changes nothing yet.
func (s *server) fillSystemInfoOrg(_ *api.SystemInfo) {
	traceHook("fillSystemInfoOrg")
}
