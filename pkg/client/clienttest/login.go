package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of OAuth logins on the host. As in the daemon, they answer
// 501 with the code not_implemented, because OAuth logins are not available
// yet.

// StartSecretLogin implements api.ServerInterface.
func (s *Server) StartSecretLogin(w http.ResponseWriter, _ *http.Request, _, _ string, _ api.StartSecretLoginParams) {
	phaseError(w, "OAuth login", 3)
}

// SubmitOperationCode implements api.ServerInterface.
func (s *Server) SubmitOperationCode(w http.ResponseWriter, _ *http.Request, _ string, _ api.SubmitOperationCodeParams) {
	phaseError(w, "OAuth login", 3)
}

// CancelOperation implements api.ServerInterface.
func (s *Server) CancelOperation(w http.ResponseWriter, _ *http.Request, _ string) {
	phaseError(w, "OAuth login", 3)
}
