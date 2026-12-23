package server

import (
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// ShutdownDaemon implements api.ServerInterface. It stops the daemon as
// SIGTERM does: it writes the answer 202 with the status stopping, sends
// it to the client, and then calls Options.Shutdown. The daemon then
// closes the API. The requests that run get a short time to end, and the
// sandboxes keep running. Windows has no SIGTERM, so on Windows this is
// the normal way to stop the daemon. A server with no Shutdown function
// answers 503 unavailable.
func (s *server) ShutdownDaemon(w http.ResponseWriter, r *http.Request, _ api.ShutdownDaemonParams) {
	if s.opts.Shutdown == nil {
		s.writeError(w, r, unavailable("this server cannot stop the daemon").
			withHint("Stop the daemon with a signal: sandpit daemon stop"))
		return
	}
	s.log.Info("daemon shutdown requested over the API (POST /v1/system/shutdown)")
	writeJSON(w, http.StatusAccepted, api.ShutdownResult{Status: api.ShutdownResultStatusStopping})
	// Send the answer before the daemon closes the API. The daemon waits
	// for the requests that run, so the answer reaches the client.
	_ = http.NewResponseController(w).Flush()
	s.opts.Shutdown()
}
