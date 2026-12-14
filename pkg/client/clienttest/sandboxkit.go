package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the kits of a sandbox. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// GetSandboxKit implements api.ServerInterface.
func (s *Server) GetSandboxKit(w http.ResponseWriter, _ *http.Request, _ api.SandboxID) {
	phaseError(w, "Kit support", 4)
}

// RecreateSandbox implements api.ServerInterface.
func (s *Server) RecreateSandbox(w http.ResponseWriter, _ *http.Request, _ api.SandboxID, _ api.RecreateSandboxParams) {
	phaseError(w, "Kit support", 4)
}
