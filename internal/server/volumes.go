package server

import (
	"context"
	"net/http"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kit volumes (volume@1) and the host-mount folders of kits
// (host-mount@1). The manager keeps them on the host (see
// internal/sandbox/volumes.go and hostmounts.go).
//
// Scopes: listVolumes and listHostMounts need read, removeVolume and
// removeHostMount need run. A volume or a folder that a running sandbox
// uses gives 409 conflict.

// volumeManager is the part of the sandbox manager that the volume
// endpoints use. *sandbox.Manager implements it. A manager without it
// gives 501.
type volumeManager interface {
	Volumes(ctx context.Context, f sandbox.VolumeFilter) ([]sandbox.Volume, error)
	RemoveVolume(ctx context.Context, name, sandbox string) error
	HostMounts(ctx context.Context, ref string) ([]sandbox.HostMount, error)
	RemoveHostMount(ctx context.Context, id string) error
}

var _ volumeManager = (*sandbox.Manager)(nil)

// volumeManager returns the manager of the volume endpoints, or writes an
// error.
func (s *server) volumeManager(w http.ResponseWriter, r *http.Request) (volumeManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	vm, ok := m.(volumeManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
			"this daemon has no kit volumes"))
		return nil, false
	}
	return vm, true
}

// ListHostMounts implements api.ServerInterface.
func (s *server) ListHostMounts(w http.ResponseWriter, r *http.Request, params api.ListHostMountsParams) {
	m, ok := s.volumeManager(w, r)
	if !ok {
		return
	}
	list, err := m.HostMounts(r.Context(), deref(params.Ref))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := api.HostMountList{Items: make([]api.HostMount, 0, len(list))}
	for _, h := range list {
		out.Items = append(out.Items, apiHostMount(h))
	}
	writeJSON(w, http.StatusOK, out)
}

// RemoveHostMount implements api.ServerInterface.
func (s *server) RemoveHostMount(w http.ResponseWriter, r *http.Request, id string) {
	m, ok := s.volumeManager(w, r)
	if !ok {
		return
	}
	if err := m.RemoveHostMount(r.Context(), id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListVolumes implements api.ServerInterface.
func (s *server) ListVolumes(w http.ResponseWriter, r *http.Request, params api.ListVolumesParams) {
	m, ok := s.volumeManager(w, r)
	if !ok {
		return
	}
	list, err := m.Volumes(r.Context(), sandbox.VolumeFilter{Sandbox: deref(params.Sandbox), Name: deref(params.Name)})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := api.VolumeList{Items: make([]api.Volume, 0, len(list))}
	for _, v := range list {
		out.Items = append(out.Items, apiVolume(v))
	}
	writeJSON(w, http.StatusOK, out)
}

// RemoveVolume implements api.ServerInterface.
func (s *server) RemoveVolume(w http.ResponseWriter, r *http.Request, name string, params api.RemoveVolumeParams) {
	m, ok := s.volumeManager(w, r)
	if !ok {
		return
	}
	if err := m.RemoveVolume(r.Context(), name, deref(params.Sandbox)); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiVolume converts a volume of the manager.
func apiVolume(v sandbox.Volume) api.Volume {
	out := api.Volume{
		Name:    v.Name,
		Sandbox: v.Sandbox,
		Path:    v.Path,
		Storage: api.VolumeStorageBlock,
		InUse:   v.InUse,
	}
	if v.Tmpfs {
		out.Storage = api.VolumeStorageTmpfs
	}
	if v.Owner != "" {
		owner := v.Owner
		out.Owner = &owner
	}
	if v.Size != "" {
		size := v.SizeBytes
		out.SizeBytes = &size
	}
	if v.UsedBytes >= 0 {
		used := v.UsedBytes
		out.UsedBytes = &used
	}
	if !v.CreatedAt.IsZero() {
		at := v.CreatedAt.UTC()
		out.CreatedAt = &at
	}
	return out
}

// apiHostMount converts a host-mount folder of the manager.
func apiHostMount(h sandbox.HostMount) api.HostMount {
	inUse := h.InUse
	out := api.HostMount{Id: h.ID, Identity: h.Identity, Path: h.Path, HostPath: h.HostPath, InUse: &inUse}
	if h.SizeBytes >= 0 {
		size := h.SizeBytes
		out.SizeBytes = &size
	}
	return out
}
