package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the kit volumes and the host mounts of kits. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

// ListHostMounts implements api.ServerInterface.
func (s *Server) ListHostMounts(w http.ResponseWriter, _ *http.Request, _ api.ListHostMountsParams) {
	phaseError(w, "Kit support", 4)
}

// RemoveHostMount implements api.ServerInterface.
func (s *Server) RemoveHostMount(w http.ResponseWriter, _ *http.Request, _ string) {
	phaseError(w, "Kit support", 4)
}

// ListVolumes implements api.ServerInterface.
func (s *Server) ListVolumes(w http.ResponseWriter, _ *http.Request, _ api.ListVolumesParams) {
	phaseError(w, "Kit support", 4)
}

// RemoveVolume implements api.ServerInterface.
func (s *Server) RemoveVolume(w http.ResponseWriter, _ *http.Request, _ string, _ api.RemoveVolumeParams) {
	phaseError(w, "Kit support", 4)
}
