package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the OCSF export of the audit log. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// GetPolicyLogOCSF implements api.ServerInterface.
func (s *Server) GetPolicyLogOCSF(w http.ResponseWriter, _ *http.Request, _ api.GetPolicyLogOCSFParams) {
	phaseError(w, "The OCSF export", 4)
}
