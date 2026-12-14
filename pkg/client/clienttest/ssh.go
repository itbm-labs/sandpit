package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the SSH endpoint of a sandbox. As in the daemon, each one
// answers 501 not_implemented with the text of the daemon.

// GetSandboxSSH implements api.ServerInterface.
func (s *Server) GetSandboxSSH(w http.ResponseWriter, _ *http.Request, _ api.SandboxID) {
	phaseError(w, "The SSH endpoint", 4)
}

// ConnectSandboxSSH implements api.ServerInterface.
func (s *Server) ConnectSandboxSSH(w http.ResponseWriter, _ *http.Request, _ api.SandboxID) {
	phaseError(w, "The SSH endpoint", 4)
}
