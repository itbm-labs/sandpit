package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The import of a template from an image archive. It is part of moving a
// sandbox, which is not available yet, so the endpoint answers 501
// not_implemented, and the settings hook changes nothing.

// ImportTemplate implements api.ServerInterface.
func (s *server) ImportTemplate(w http.ResponseWriter, r *http.Request, _ api.ImportTemplateParams) {
	s.writeError(w, r, phaseError("Moving a sandbox", 4))
}

// fillSettingsImport sets the template fields of the daemon settings:
// the base image and the templates of the agents. GetDaemonSettings and
// UpdateDaemonSettings call it. It changes nothing yet.
func (s *server) fillSettingsImport(_ *api.DaemonSettings) {
	traceHook("fillSettingsImport")
}
