package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the kit library. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// ListKits implements api.ServerInterface.
func (s *Server) ListKits(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Kit support", 4)
}

// PullKit implements api.ServerInterface.
func (s *Server) PullKit(w http.ResponseWriter, _ *http.Request, _ api.PullKitParams) {
	phaseError(w, "Kit support", 4)
}

// InspectKit implements api.ServerInterface.
func (s *Server) InspectKit(w http.ResponseWriter, _ *http.Request, _ api.InspectKitParams) {
	phaseError(w, "Kit support", 4)
}

// RemoveKit implements api.ServerInterface.
func (s *Server) RemoveKit(w http.ResponseWriter, _ *http.Request, _ string) {
	phaseError(w, "Kit support", 4)
}
