package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the organisation policy. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// GetOrgPolicy implements api.ServerInterface.
func (s *Server) GetOrgPolicy(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Organisation policy", 4)
}

// ReloadOrgPolicy implements api.ServerInterface.
func (s *Server) ReloadOrgPolicy(w http.ResponseWriter, _ *http.Request, _ api.ReloadOrgPolicyParams) {
	phaseError(w, "Organisation policy", 4)
}
