package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// SaveTemplate implements api.ServerInterface. As in the daemon, it answers
// 501 with the code not_implemented, because saving a sandbox as a template
// is not available yet.
func (s *Server) SaveTemplate(w http.ResponseWriter, _ *http.Request, _ api.SaveTemplateParams) {
	phaseError(w, "Saving a sandbox as a template", 3)
}
