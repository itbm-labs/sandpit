package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the API tokens. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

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
