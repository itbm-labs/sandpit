package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the event sinks. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// ListEventSinks implements api.ServerInterface.
func (s *Server) ListEventSinks(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Event sinks", 4)
}

// PutEventSinkCredential implements api.ServerInterface.
func (s *Server) PutEventSinkCredential(w http.ResponseWriter, _ *http.Request, _ string, _ api.PutEventSinkCredentialParams) {
	phaseError(w, "Event sinks", 4)
}
