package server

import (
	"net/http"

	"github.com/itbm/sandpit/internal/sandbox"
	"github.com/itbm/sandpit/pkg/api"
)

// The kits of a sandbox. Kits are not available yet, so each endpoint
// answers 501 not_implemented. A create request with kits also answers
// 501. The other hooks change nothing.

// GetSandboxKit implements api.ServerInterface.
func (s *server) GetSandboxKit(w http.ResponseWriter, r *http.Request, _ api.SandboxID) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// RecreateSandbox implements api.ServerInterface.
func (s *server) RecreateSandbox(w http.ResponseWriter, r *http.Request, _ api.SandboxID, _ api.RecreateSandboxParams) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// createKitOptions adds the kits of a create request to req.
// CreateSandbox calls it after the scope check of the token. A request
// with kits gives 501, because the daemon cannot use kits yet.
func (s *server) createKitOptions(_ *http.Request, body *api.SandboxCreate, _ *sandbox.CreateRequest) *apiError {
	traceHook("createKitOptions")
	if body.Kits != nil && len(*body.Kits) > 0 {
		return phaseError("Kit support", 4)
	}
	return nil
}

// fillSandboxKit sets the kit summary of a sandbox. apiSandbox calls it.
// No sandbox has kits yet, so it changes nothing.
func fillSandboxKit(_ *api.Sandbox, _ *sandbox.Sandbox) {
	traceHook("fillSandboxKit")
}

// fillSystemInfoKits sets the kit fields of the system information.
// GetSystemInfo calls it. It changes nothing yet.
func (s *server) fillSystemInfoKits(_ *api.SystemInfo) {
	traceHook("fillSystemInfoKits")
}
