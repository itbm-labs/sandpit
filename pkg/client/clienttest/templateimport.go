package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the template import. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// ImportTemplate implements api.ServerInterface.
func (s *Server) ImportTemplate(w http.ResponseWriter, _ *http.Request, _ api.ImportTemplateParams) {
	phaseError(w, "Moving a sandbox", 4)
}
