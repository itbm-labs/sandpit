package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The credential helpers. As in the daemon, each endpoint answers 501
// not_implemented with the text of the daemon, and the hook changes
// nothing.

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

// refuseHelperSecret returns the answer for a value write over a secret
// that a credential helper gives, or nil. PutSecret calls it with s.mu
// held, after it reads the value and before it changes anything. It
// returns nil yet.
func (s *Server) refuseHelperSecret(_, _ string) *api.Error {
	return nil
}
