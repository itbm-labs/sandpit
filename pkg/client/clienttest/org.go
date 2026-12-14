package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The organisation policy. As in the daemon, each endpoint answers 501
// not_implemented with the text of the daemon, and the hooks change
// nothing.

// GetOrgPolicy implements api.ServerInterface.
func (s *Server) GetOrgPolicy(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Organisation policy", 4)
}

// ReloadOrgPolicy implements api.ServerInterface.
func (s *Server) ReloadOrgPolicy(w http.ResponseWriter, _ *http.Request, _ api.ReloadOrgPolicyParams) {
	phaseError(w, "Organisation policy", 4)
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
// with s.mu held, before they change anything. It returns nil yet.
func (s *Server) refuseLocked(_ policyChange) *api.Error {
	return nil
}

// fillPolicyCheckOrg sets the organisation part of a policy check.
// CheckPolicy calls it with s.mu held. It changes nothing yet.
func (s *Server) fillPolicyCheckOrg(_ *api.PolicyCheckResult) {}

// fillSystemInfoOrg sets the organisation policy of the system
// information. GetSystemInfo calls it with s.mu held. It changes nothing
// yet.
func (s *Server) fillSystemInfoOrg(_ *api.SystemInfo) {}
