package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the remote access of the daemon. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// GetRemoteAccess implements api.ServerInterface.
func (s *Server) GetRemoteAccess(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Remote host access", 4)
}

// CreateTLSClient implements api.ServerInterface.
func (s *Server) CreateTLSClient(w http.ResponseWriter, _ *http.Request, _ api.CreateTLSClientParams) {
	phaseError(w, "Remote host access", 4)
}
