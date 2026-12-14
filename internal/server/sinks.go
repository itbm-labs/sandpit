package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The event sinks. They are not available yet, so each endpoint answers
// 501 not_implemented.

// SinkService gives the event sinks (Options.Sinks).
type SinkService interface{}

// ListEventSinks implements api.ServerInterface.
func (s *server) ListEventSinks(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Event sinks", 4))
}

// PutEventSinkCredential implements api.ServerInterface.
func (s *server) PutEventSinkCredential(w http.ResponseWriter, r *http.Request, _ string, _ api.PutEventSinkCredentialParams) {
	s.writeError(w, r, phaseError("Event sinks", 4))
}
