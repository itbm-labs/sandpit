package clienttest

import "net/http"

// The endpoints of the daemon settings. As in the daemon, they answer 501
// with the code not_implemented, because they are not available yet.

// GetDaemonSettings implements api.ServerInterface.
func (s *Server) GetDaemonSettings(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Daemon settings over the API", 3)
}

// UpdateDaemonSettings implements api.ServerInterface.
func (s *Server) UpdateDaemonSettings(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Daemon settings over the API", 3)
}
