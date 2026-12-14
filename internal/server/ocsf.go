package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The OCSF export of the audit log and of the event stream. It is not
// available yet, so both answer 501 not_implemented.

// GetPolicyLogOCSF implements api.ServerInterface.
func (s *server) GetPolicyLogOCSF(w http.ResponseWriter, r *http.Request, _ api.GetPolicyLogOCSFParams) {
	s.writeError(w, r, phaseError("The OCSF export", 4))
}

// streamEventsOCSF writes the event stream in the OCSF format. GetEvents
// calls it for format=ocsf. It answers 501 yet.
func (s *server) streamEventsOCSF(w http.ResponseWriter, r *http.Request, _ api.GetEventsParams) {
	traceHook("streamEventsOCSF")
	s.writeError(w, r, phaseError("The OCSF export", 4))
}
