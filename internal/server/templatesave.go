package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// SaveTemplate implements api.ServerInterface. Saving a sandbox as a
// template is not available yet, so the endpoint answers 501 with the code
// not_implemented.
func (s *server) SaveTemplate(w http.ResponseWriter, r *http.Request, _ api.SaveTemplateParams) {
	s.writeError(w, r, phaseError("Saving a sandbox as a template", 3))
}
