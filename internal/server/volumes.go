package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The kit volumes and the host mounts of kits. Kits are not available
// yet, so each endpoint answers 501 not_implemented.

// ListHostMounts implements api.ServerInterface.
func (s *server) ListHostMounts(w http.ResponseWriter, r *http.Request, _ api.ListHostMountsParams) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// RemoveHostMount implements api.ServerInterface.
func (s *server) RemoveHostMount(w http.ResponseWriter, r *http.Request, _ string) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// ListVolumes implements api.ServerInterface.
func (s *server) ListVolumes(w http.ResponseWriter, r *http.Request, _ api.ListVolumesParams) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// RemoveVolume implements api.ServerInterface.
func (s *server) RemoveVolume(w http.ResponseWriter, r *http.Request, _ string, _ api.RemoveVolumeParams) {
	s.writeError(w, r, phaseError("Kit support", 4))
}
