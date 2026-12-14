package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The remote access of the daemon: SSH and mutual TLS. Remote host
// access is not available yet, so each endpoint answers 501
// not_implemented.

// RemoteAccess gives the remote access settings of the daemon
// (Options.Remote).
type RemoteAccess interface{}

// GetRemoteAccess implements api.ServerInterface.
func (s *server) GetRemoteAccess(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Remote host access", 4))
}

// CreateTLSClient implements api.ServerInterface.
func (s *server) CreateTLSClient(w http.ResponseWriter, r *http.Request, _ api.CreateTLSClientParams) {
	s.writeError(w, r, phaseError("Remote host access", 4))
}
