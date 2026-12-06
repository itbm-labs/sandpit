package server

import "net/http"

// ClearMirror implements api.ServerInterface. The registry mirror is not
// available yet, so the endpoint answers 501 with the code
// not_implemented.
func (s *server) ClearMirror(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("The registry mirror", 3))
}
