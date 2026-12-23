package server

import (
	"net/http"
	"strings"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// maxSaveExcludes is the largest number of paths in TemplateSave.exclude,
// as in the API description.
const maxSaveExcludes = 64

// SaveTemplate implements api.ServerInterface. It starts an operation of
// the kind template.save, which saves a sandbox as a template. The manager
// checks the reference and the paths; the server checks only that the
// fields are there.
func (s *server) SaveTemplate(w http.ResponseWriter, r *http.Request, _ api.SaveTemplateParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var body api.TemplateSave
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	switch {
	case strings.TrimSpace(body.Sandbox) == "":
		s.writeError(w, r, invalid("sandbox is required").withHint(`For example {"sandbox": "my-box", "ref": "my-template:1"}.`))
		return
	case strings.TrimSpace(body.Ref) == "":
		s.writeError(w, r, invalid("ref is required").withHint(`For example {"sandbox": "my-box", "ref": "my-template:1"}.`))
		return
	case body.Exclude != nil && len(*body.Exclude) > maxSaveExcludes:
		s.writeError(w, r, invalid("too many paths to exclude: %d (the limit is %d)", len(*body.Exclude), maxSaveExcludes))
		return
	}
	op, err := m.SaveTemplate(background(r), saveRequest(body))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}
