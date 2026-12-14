package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The import of a template from an image archive. As in the daemon, the
// endpoint answers 501 not_implemented with the text of the daemon, and
// the settings hook changes nothing.

// ImportTemplate implements api.ServerInterface.
func (s *Server) ImportTemplate(w http.ResponseWriter, _ *http.Request, _ api.ImportTemplateParams) {
	phaseError(w, "Moving a sandbox", 4)
}

// fillSettingsImport sets the template fields of the daemon settings: the
// base image and the templates of the agents. GetDaemonSettings and
// UpdateDaemonSettings call it with s.mu held. It changes nothing yet.
func (s *Server) fillSettingsImport(_ *api.DaemonSettings) {}
