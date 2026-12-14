package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The kit library: list, pull, inspect and remove kits. Kits are not
// available yet, so each endpoint answers 501 not_implemented.

// ListKits implements api.ServerInterface.
func (s *server) ListKits(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// PullKit implements api.ServerInterface.
func (s *server) PullKit(w http.ResponseWriter, r *http.Request, _ api.PullKitParams) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// InspectKit implements api.ServerInterface.
func (s *server) InspectKit(w http.ResponseWriter, r *http.Request, _ api.InspectKitParams) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// RemoveKit implements api.ServerInterface.
func (s *server) RemoveKit(w http.ResponseWriter, r *http.Request, _ string) {
	s.writeError(w, r, phaseError("Kit support", 4))
}
