package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The API tokens. As in the daemon, each endpoint answers 501
// not_implemented with the text of the daemon. The fake accepts each
// request with no token check, and the hooks change nothing.

// ListTokens implements api.ServerInterface.
func (s *Server) ListTokens(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Remote host access", 4)
}

// CreateToken implements api.ServerInterface.
func (s *Server) CreateToken(w http.ResponseWriter, _ *http.Request, _ api.CreateTokenParams) {
	phaseError(w, "Remote host access", 4)
}

// DeleteToken implements api.ServerInterface.
func (s *Server) DeleteToken(w http.ResponseWriter, _ *http.Request, _ string) {
	phaseError(w, "Remote host access", 4)
}

// authenticate wraps the handler of the API, after the record of the
// request. It can refuse a request with no valid token (401
// unauthenticated). It accepts all requests yet.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return next
}

// fillSystemInfoRemote sets the daemon ID and the client access of the
// system information. GetSystemInfo calls it with s.mu held. It changes
// nothing yet.
func (s *Server) fillSystemInfoRemote(_ *api.SystemInfo, _ *http.Request) {}
