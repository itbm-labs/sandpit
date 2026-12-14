package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the export and the import of a sandbox. As in the daemon,
// each one answers 501 not_implemented with the text of the daemon.

// GetSandboxExportManifest implements api.ServerInterface.
func (s *Server) GetSandboxExportManifest(w http.ResponseWriter, _ *http.Request, _ api.SandboxID) {
	phaseError(w, "Moving a sandbox", 4)
}

// ExportSandbox implements api.ServerInterface.
func (s *Server) ExportSandbox(w http.ResponseWriter, _ *http.Request, _ api.SandboxID, _ api.ExportSandboxParams) {
	phaseError(w, "Moving a sandbox", 4)
}

// CheckSandboxImport implements api.ServerInterface.
func (s *Server) CheckSandboxImport(w http.ResponseWriter, _ *http.Request, _ api.CheckSandboxImportParams) {
	phaseError(w, "Moving a sandbox", 4)
}

// ImportSandbox implements api.ServerInterface.
func (s *Server) ImportSandbox(w http.ResponseWriter, _ *http.Request, _ api.ImportSandboxParams) {
	phaseError(w, "Moving a sandbox", 4)
}
