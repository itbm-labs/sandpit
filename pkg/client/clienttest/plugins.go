package clienttest

import (
	"net/http"
)

// The endpoints of the driver plug-ins. As in the daemon, each one answers
// 501 not_implemented with the text of the daemon.

// ListDriverPlugins implements api.ServerInterface.
func (s *Server) ListDriverPlugins(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Driver plug-ins", 4)
}
