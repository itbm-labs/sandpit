package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of review mode. As in the daemon, they answer 501 with the
// code not_implemented, because review mode is not available yet.

// GetSandboxDiff implements api.ServerInterface.
func (s *Server) GetSandboxDiff(w http.ResponseWriter, _ *http.Request, _ api.SandboxID, _ api.GetSandboxDiffParams) {
	phaseError(w, "Review mode", 3)
}

// GetSandboxPatch implements api.ServerInterface.
func (s *Server) GetSandboxPatch(w http.ResponseWriter, _ *http.Request, _ api.SandboxID, _ api.GetSandboxPatchParams) {
	phaseError(w, "Review mode", 3)
}

// ApplySandboxChanges implements api.ServerInterface.
func (s *Server) ApplySandboxChanges(w http.ResponseWriter, _ *http.Request, _ api.SandboxID, _ api.ApplySandboxChangesParams) {
	phaseError(w, "Review mode", 3)
}
