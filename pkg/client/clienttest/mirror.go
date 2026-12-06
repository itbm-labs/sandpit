package clienttest

import "net/http"

// ClearMirror implements api.ServerInterface. As in the daemon, it answers
// 501 with the code not_implemented, because the registry mirror is not
// available yet.
func (s *Server) ClearMirror(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "The registry mirror", 3)
}
