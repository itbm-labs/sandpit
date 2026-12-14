package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the credential helpers. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// PutSecretHelper implements api.ServerInterface.
func (s *Server) PutSecretHelper(w http.ResponseWriter, _ *http.Request, _ string, _ string, _ api.PutSecretHelperParams) {
	phaseError(w, "Credential helpers", 4)
}

// ListSecretHelpers implements api.ServerInterface.
func (s *Server) ListSecretHelpers(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Credential helpers", 4)
}

// ListSecretHelperKeys implements api.ServerInterface.
func (s *Server) ListSecretHelperKeys(w http.ResponseWriter, _ *http.Request, _ string) {
	phaseError(w, "Credential helpers", 4)
}
