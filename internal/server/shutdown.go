package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// ShutdownDaemon implements api.ServerInterface. A shutdown over the API is
// not available yet, so the endpoint answers 501 with the code
// not_implemented. The daemon stops on SIGTERM.
func (s *server) ShutdownDaemon(w http.ResponseWriter, r *http.Request, _ api.ShutdownDaemonParams) {
	s.writeError(w, r, phaseError("Daemon shutdown over the API", 3))
}
