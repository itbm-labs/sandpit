package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The export and the import of a sandbox bundle. Moving a sandbox is not
// available yet, so each endpoint answers 501 not_implemented.

// GetSandboxExportManifest implements api.ServerInterface.
func (s *server) GetSandboxExportManifest(w http.ResponseWriter, r *http.Request, _ api.SandboxID) {
	s.writeError(w, r, phaseError("Moving a sandbox", 4))
}

// ExportSandbox implements api.ServerInterface.
func (s *server) ExportSandbox(w http.ResponseWriter, r *http.Request, _ api.SandboxID, _ api.ExportSandboxParams) {
	s.writeError(w, r, phaseError("Moving a sandbox", 4))
}

// CheckSandboxImport implements api.ServerInterface.
func (s *server) CheckSandboxImport(w http.ResponseWriter, r *http.Request, _ api.CheckSandboxImportParams) {
	s.writeError(w, r, phaseError("Moving a sandbox", 4))
}

// ImportSandbox implements api.ServerInterface.
func (s *server) ImportSandbox(w http.ResponseWriter, r *http.Request, _ api.ImportSandboxParams) {
	s.writeError(w, r, phaseError("Moving a sandbox", 4))
}
