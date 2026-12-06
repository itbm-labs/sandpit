package server

import "net/http"

// The endpoints of the daemon settings. They are not available yet, so each
// endpoint answers 501 with the code not_implemented.

// GetDaemonSettings implements api.ServerInterface.
func (s *server) GetDaemonSettings(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Daemon settings over the API", 3))
}

// UpdateDaemonSettings implements api.ServerInterface.
func (s *server) UpdateDaemonSettings(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Daemon settings over the API", 3))
}
