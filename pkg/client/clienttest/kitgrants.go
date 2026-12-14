package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the kit grants. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// ListKitGrants implements api.ServerInterface.
func (s *Server) ListKitGrants(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Kit support", 4)
}

// PutKitGrant implements api.ServerInterface.
func (s *Server) PutKitGrant(w http.ResponseWriter, _ *http.Request, _ api.PutKitGrantParams) {
	phaseError(w, "Kit support", 4)
}

// DeleteKitGrant implements api.ServerInterface.
func (s *Server) DeleteKitGrant(w http.ResponseWriter, _ *http.Request, _ string) {
	phaseError(w, "Kit support", 4)
}
