package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of OAuth logins on the host. OAuth logins are not available
// yet, so each endpoint answers 501 with the code not_implemented. No
// handler reads the body, so an authorisation code cannot get into a log or
// an answer.

// StartSecretLogin implements api.ServerInterface.
func (s *server) StartSecretLogin(w http.ResponseWriter, r *http.Request, _, _ string, _ api.StartSecretLoginParams) {
	s.writeError(w, r, phaseError("OAuth login", 3))
}

// SubmitOperationCode implements api.ServerInterface.
func (s *server) SubmitOperationCode(w http.ResponseWriter, r *http.Request, _ string, _ api.SubmitOperationCodeParams) {
	s.writeError(w, r, phaseError("OAuth login", 3))
}

// CancelOperation implements api.ServerInterface. Only the operations of an
// OAuth login and of a template save can be cancelled, and neither is
// available yet.
func (s *server) CancelOperation(w http.ResponseWriter, r *http.Request, _ string) {
	s.writeError(w, r, phaseError("OAuth login", 3))
}
