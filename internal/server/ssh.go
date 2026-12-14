package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The SSH endpoint of a sandbox. It is not available yet, so each
// endpoint answers 501 not_implemented.

// GetSandboxSSH implements api.ServerInterface.
func (s *server) GetSandboxSSH(w http.ResponseWriter, r *http.Request, _ api.SandboxID) {
	s.writeError(w, r, phaseError("The SSH endpoint", 4))
}

// ConnectSandboxSSH implements api.ServerInterface.
func (s *server) ConnectSandboxSSH(w http.ResponseWriter, r *http.Request, _ api.SandboxID) {
	s.writeError(w, r, phaseError("The SSH endpoint", 4))
}
