package clienttest

import (
	"context"
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// shutdownWait is the time that the requests that run get after a
// shutdown call, as in the daemon.
const shutdownWait = 5 * time.Second

// ShutdownDaemon implements api.ServerInterface. As in the daemon, it
// answers 202 with the status stopping, and then the fake stops: it closes
// its socket, ends the event streams, and closes each connection when its
// request ends. After that, a client cannot connect, as for a daemon that
// does not run. RequestsTo("POST", "/v1/system/shutdown") gives the calls.
func (s *Server) ShutdownDaemon(w http.ResponseWriter, _ *http.Request, _ api.ShutdownDaemonParams) {
	writeJSON(w, http.StatusAccepted, api.ShutdownResult{Status: api.ShutdownResultStatusStopping})
	_ = http.NewResponseController(w).Flush()
	go s.stopServing()
}

// stopServing stops the HTTP server of the fake, as the daemon does after
// a shutdown call. Close still removes the socket folder.
func (s *Server) stopServing() {
	s.mu.Lock()
	for ch := range s.eventSubs {
		close(ch)
		delete(s.eventSubs, ch)
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
	defer cancel()
	if err := s.srv.Shutdown(ctx); err != nil {
		_ = s.srv.Close()
	}
}
