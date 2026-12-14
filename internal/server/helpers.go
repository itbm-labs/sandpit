package server

import (
	"net/http"

	"github.com/itbm/sandpit/internal/secrets"
	"github.com/itbm/sandpit/pkg/api"
)

// The credential helpers. They are not available yet, so each endpoint
// answers 501 not_implemented, and the hooks change nothing.

// PutSecretHelper implements api.ServerInterface.
func (s *server) PutSecretHelper(w http.ResponseWriter, r *http.Request, _ string, _ string, _ api.PutSecretHelperParams) {
	s.writeError(w, r, phaseError("Credential helpers", 4))
}

// ListSecretHelpers implements api.ServerInterface.
func (s *server) ListSecretHelpers(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Credential helpers", 4))
}

// ListSecretHelperKeys implements api.ServerInterface.
func (s *server) ListSecretHelperKeys(w http.ResponseWriter, r *http.Request, _ string) {
	s.writeError(w, r, phaseError("Credential helpers", 4))
}

// fillSecretHelper sets the helper of a secret. The secret conversion
// calls it. It changes nothing yet.
func fillSecretHelper(_ *api.Secret, _ secrets.Entry) {
	traceHook("fillSecretHelper")
}

// refuseHelperSecret returns the answer for a value write over a secret
// that a credential helper gives, or nil. PutSecret calls it after it
// checks the scope. It returns nil yet.
func (s *server) refuseHelperSecret(_, _ string) *apiError {
	traceHook("refuseHelperSecret")
	return nil
}
