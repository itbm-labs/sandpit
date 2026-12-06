package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of review mode. Review mode is not available yet, so each
// endpoint answers 501 with the code not_implemented.

// GetSandboxDiff implements api.ServerInterface.
func (s *server) GetSandboxDiff(w http.ResponseWriter, r *http.Request, _ api.SandboxID, _ api.GetSandboxDiffParams) {
	s.writeError(w, r, phaseError("Review mode", 3))
}

// GetSandboxPatch implements api.ServerInterface.
func (s *server) GetSandboxPatch(w http.ResponseWriter, r *http.Request, _ api.SandboxID, _ api.GetSandboxPatchParams) {
	s.writeError(w, r, phaseError("Review mode", 3))
}

// ApplySandboxChanges implements api.ServerInterface.
func (s *server) ApplySandboxChanges(w http.ResponseWriter, r *http.Request, _ api.SandboxID, _ api.ApplySandboxChangesParams) {
	s.writeError(w, r, phaseError("Review mode", 3))
}
