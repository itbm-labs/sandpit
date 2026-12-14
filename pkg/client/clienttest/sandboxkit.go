package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The kits of a sandbox. As in the daemon, each endpoint answers 501
// not_implemented with the text of the daemon, and a create request with
// kits answers 501 too. The other hooks change nothing.

// GetSandboxKit implements api.ServerInterface.
func (s *Server) GetSandboxKit(w http.ResponseWriter, _ *http.Request, _ api.SandboxID) {
	phaseError(w, "Kit support", 4)
}

// RecreateSandbox implements api.ServerInterface.
func (s *Server) RecreateSandbox(w http.ResponseWriter, _ *http.Request, _ api.SandboxID, _ api.RecreateSandboxParams) {
	phaseError(w, "Kit support", 4)
}

// createKitOptions applies the kits of a create request to sb, the new
// sandbox. CreateSandbox calls it with s.mu held, after it checks the
// request and before it adds the sandbox. A non-nil error stops the
// create. As in the daemon, a request with kits gives 501.
func (s *Server) createKitOptions(req *api.SandboxCreate, _ *api.Sandbox) *api.Error {
	if req.Kits != nil && len(*req.Kits) > 0 {
		return phaseErr("Kit support", 4)
	}
	return nil
}

// fillSystemInfoKits sets the kit fields of the system information.
// GetSystemInfo calls it with s.mu held. It changes nothing yet.
func (s *Server) fillSystemInfoKits(_ *api.SystemInfo) {}
