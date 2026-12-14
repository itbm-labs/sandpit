package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The OCSF export of the audit log and of the event stream. As in the
// daemon, both answer 501 not_implemented with the text of the daemon.

// GetPolicyLogOCSF implements api.ServerInterface.
func (s *Server) GetPolicyLogOCSF(w http.ResponseWriter, _ *http.Request, _ api.GetPolicyLogOCSFParams) {
	phaseError(w, "The OCSF export", 4)
}

// streamEventsOCSF writes the event stream in the OCSF format. GetEvents
// calls it for format=ocsf, with s.mu not held. It answers 501 yet.
func (s *Server) streamEventsOCSF(w http.ResponseWriter, _ *http.Request, _ api.GetEventsParams) {
	phaseError(w, "The OCSF export", 4)
}
