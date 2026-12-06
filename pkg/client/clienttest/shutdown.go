package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// ShutdownDaemon implements api.ServerInterface. As in the daemon, it
// answers 501 with the code not_implemented, because a shutdown over the
// API is not available yet.
func (s *Server) ShutdownDaemon(w http.ResponseWriter, _ *http.Request, _ api.ShutdownDaemonParams) {
	phaseError(w, "Daemon shutdown over the API", 3)
}
