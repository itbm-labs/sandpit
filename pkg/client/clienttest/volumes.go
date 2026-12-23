package clienttest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kit volumes (volume@1) and the host-mount folders of kits
// (host-mount@1).
//
// The fake keeps them in memory. AddVolume and AddHostMount add one, and
// Volumes and HostMounts return them. The endpoints check a request as the
// daemon does, in short:
//
//   - GET /v1/volumes: sandbox and name select volumes. A name that is not
//     16 lower-case hex digits gives 400.
//   - DELETE /v1/volumes/{name}: a name that is not valid gives 400. An
//     unknown volume gives 404. A name that more than one sandbox has, with
//     no sandbox, gives 400. A tmpfs volume and a volume that is in use
//     (in_use) give 409. Otherwise the volume goes, with 204.
//   - GET /v1/kits/host-mounts: ref selects the folders of the identity of
//     that kit reference: the repository of a registry reference, or
//     "oci-layout:" and the folder of a layout reference. A folder
//     reference gives 400.
//   - DELETE /v1/kits/host-mounts/{id}: an ID that is not valid gives 400.
//     An unknown folder gives 404, and a folder that is in use gives 409.

// volumeNameLen is the length of a volume name: hex digits.
const volumeNameLen = 16

// volumeData is the volume data of one fake daemon. Use it only with s.mu
// held.
type volumeData struct {
	volumes    []api.Volume
	hostMounts []api.HostMount
}

// volumeTable holds the volume data of each fake daemon. The Server type
// has no field for it, so the data is in this table. A cleanup removes the
// data of a Server that is not reachable. Lock order: s.mu, then
// volumeTable.mu.
var volumeTable = struct {
	mu   sync.Mutex
	data map[weak.Pointer[Server]]*volumeData
}{data: map[weak.Pointer[Server]]*volumeData{}}

// volumesOf returns the volume data of s. The caller holds s.mu.
func (s *Server) volumesOf() *volumeData {
	key := weak.Make(s)
	volumeTable.mu.Lock()
	defer volumeTable.mu.Unlock()
	d, ok := volumeTable.data[key]
	if !ok {
		d = &volumeData{}
		volumeTable.data[key] = d
		runtime.AddCleanup(s, func(k weak.Pointer[Server]) {
			volumeTable.mu.Lock()
			delete(volumeTable.data, k)
			volumeTable.mu.Unlock()
		}, key)
	}
	return d
}

// AddVolume adds a volume to the fake and returns it as the fake keeps it.
// The fake sets the fields that v does not set: name (from the path, as
// the daemon does), storage (block) and created_at (now). A volume with
// the same sandbox and name is replaced. Do not call it under Lock.
func (s *Server) AddVolume(v api.Volume) api.Volume {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.volumesOf()
	if v.Name == "" {
		v.Name = shortHash(v.Path)
	}
	if v.Storage == "" {
		v.Storage = api.VolumeStorageBlock
	}
	if v.CreatedAt == nil {
		v.CreatedAt = ptr(time.Now().UTC())
	}
	v = cloneVolume(v)
	if i := slices.IndexFunc(d.volumes, func(x api.Volume) bool { return x.Sandbox == v.Sandbox && x.Name == v.Name }); i >= 0 {
		d.volumes[i] = v
	} else {
		d.volumes = append(d.volumes, v)
	}
	return cloneVolume(v)
}

// Volumes returns the volumes of the fake, by sandbox and path.
func (s *Server) Volumes() []api.Volume {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.volumeList("", "")
}

// AddHostMount adds a host-mount folder to the fake and returns it as the
// fake keeps it. The fake sets the fields that h does not set: id (from
// the identity and the path, as the daemon does), host_path and in_use
// (false). A folder with the same ID is replaced. Do not call it under
// Lock.
func (s *Server) AddHostMount(h api.HostMount) api.HostMount {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.volumesOf()
	if h.Id == "" {
		h.Id = shortHash(h.Identity) + "-" + shortHash(h.Path)
	}
	if h.HostPath == "" {
		h.HostPath = "/var/lib/sandpit/host-mounts/" + strings.ReplaceAll(h.Id, "-", "/")
	}
	if h.InUse == nil {
		h.InUse = ptr(false)
	}
	h = cloneHostMount(h)
	if i := slices.IndexFunc(d.hostMounts, func(x api.HostMount) bool { return x.Id == h.Id }); i >= 0 {
		d.hostMounts[i] = h
	} else {
		d.hostMounts = append(d.hostMounts, h)
	}
	return cloneHostMount(h)
}

// HostMounts returns the host-mount folders of the fake, by identity and
// path.
func (s *Server) HostMounts() []api.HostMount {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostMountList("")
}

// ListHostMounts implements api.ServerInterface.
func (s *Server) ListHostMounts(w http.ResponseWriter, _ *http.Request, params api.ListHostMountsParams) {
	identity := ""
	if ref := strings.TrimSpace(deref(params.Ref)); ref != "" {
		id, e := hostMountIdentity(ref)
		if e != nil {
			writeAPIError(w, e)
			return
		}
		identity = id
	}
	s.mu.Lock()
	out := api.HostMountList{Items: s.hostMountList(identity)}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

// RemoveHostMount implements api.ServerInterface.
func (s *Server) RemoveHostMount(w http.ResponseWriter, _ *http.Request, id string) {
	if !validHostMountID(id) {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the host-mount ID %q is not valid", id),
			"List the host-mount folders with: sandpit kit host-mounts ls")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.volumesOf()
	i := slices.IndexFunc(d.hostMounts, func(h api.HostMount) bool { return h.Id == id })
	switch {
	case i < 0:
		writeError(w, http.StatusNotFound, "not_found", "no host-mount folder "+id, "List the host-mount folders with: sandpit kit host-mounts ls")
	case deref(d.hostMounts[i].InUse):
		writeError(w, http.StatusConflict, "conflict", "the host-mount folder "+id+" is in use", "Stop the sandboxes of the kit first. List them with: sandpit ls")
	default:
		d.hostMounts = slices.Delete(d.hostMounts, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	}
}

// ListVolumes implements api.ServerInterface.
func (s *Server) ListVolumes(w http.ResponseWriter, _ *http.Request, params api.ListVolumesParams) {
	name := deref(params.Name)
	if name != "" && !validVolumeName(name) {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the volume name %q is not valid", name),
			"List the volumes with: sandpit kit volumes ls")
		return
	}
	s.mu.Lock()
	out := api.VolumeList{Items: s.volumeList(deref(params.Sandbox), name)}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

// RemoveVolume implements api.ServerInterface.
func (s *Server) RemoveVolume(w http.ResponseWriter, _ *http.Request, name string, params api.RemoveVolumeParams) {
	const listHint = "List the volumes with: sandpit kit volumes ls"
	if !validVolumeName(name) {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the volume name %q is not valid", name), listHint)
		return
	}
	sb := deref(params.Sandbox)
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.volumesOf()
	var found []int
	for i, v := range d.volumes {
		if v.Name == name && (sb == "" || v.Sandbox == sb) {
			found = append(found, i)
		}
	}
	switch {
	case len(found) == 0:
		writeError(w, http.StatusNotFound, "not_found", "no volume "+name, listHint)
		return
	case len(found) > 1:
		writeError(w, http.StatusBadRequest, "invalid_argument", "more than one sandbox name has a volume "+name,
			"Give the sandbox name: sandpit kit volumes rm "+name+" --sandbox NAME")
		return
	}
	v := d.volumes[found[0]]
	if v.Storage == api.VolumeStorageTmpfs {
		writeError(w, http.StatusConflict, "conflict", "the volume "+name+" of sandbox "+v.Sandbox+" is a tmpfs volume; it goes when the sandbox stops",
			"Stop the sandbox, and the volume goes: sandpit stop "+v.Sandbox)
		return
	}
	if v.InUse {
		writeError(w, http.StatusConflict, "conflict", "the volume "+name+" of sandbox "+v.Sandbox+" is in use",
			"Stop the sandbox first: sandpit stop "+v.Sandbox)
		return
	}
	d.volumes = slices.Delete(d.volumes, found[0], found[0]+1)
	w.WriteHeader(http.StatusNoContent)
}

// volumeList returns the volumes of the sandbox name sandbox with the name
// name; empty selects all. The caller holds s.mu.
func (s *Server) volumeList(sandbox, name string) []api.Volume {
	out := []api.Volume{}
	for _, v := range s.volumesOf().volumes {
		if sandbox != "" && v.Sandbox != sandbox || name != "" && v.Name != name {
			continue
		}
		out = append(out, cloneVolume(v))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sandbox != out[j].Sandbox {
			return out[i].Sandbox < out[j].Sandbox
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// hostMountList returns the host-mount folders of the kit identity
// identity; empty selects all. The caller holds s.mu.
func (s *Server) hostMountList(identity string) []api.HostMount {
	out := []api.HostMount{}
	for _, h := range s.volumesOf().hostMounts {
		if identity != "" && h.Identity != identity {
			continue
		}
		out = append(out, cloneHostMount(h))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Identity != out[j].Identity {
			return out[i].Identity < out[j].Identity
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// hostMountIdentity returns the identity of the kit reference ref, as the
// daemon does (kits.KitIdentity), or the error of the daemon.
func hostMountIdentity(ref string) (string, *api.Error) {
	invalid := func(msg string) *api.Error {
		return &api.Error{Code: "invalid_argument", Message: msg, Reason: ptr(reasonKitInvalid)}
	}
	switch {
	case strings.HasPrefix(ref, "oci-layout:"):
		p := strings.TrimPrefix(ref, "oci-layout:")
		if i := strings.LastIndex(p, ":"); i > strings.LastIndexAny(p, `/\`) {
			p = p[:i]
		}
		if !isHostAbs(p) {
			return "", invalid(fmt.Sprintf("the kit reference %q must give an absolute path after oci-layout:", ref))
		}
		return "oci-layout:" + p, nil
	case strings.HasPrefix(ref, ".") || strings.HasPrefix(ref, "/"):
		return "", invalid(fmt.Sprintf("the kit %q is a folder; build it first with: sandpit kit build %s", ref, ref))
	}
	n, err := imageref.Normalise(ref)
	if err != nil {
		return "", invalid(fmt.Sprintf("the kit reference %q is not valid", ref))
	}
	if i := strings.Index(n, "@"); i >= 0 {
		n = n[:i]
	} else if i := strings.LastIndex(n, ":"); i > strings.LastIndex(n, "/") {
		n = n[:i]
	}
	return n, nil
}

// shortHash returns the first 16 hex digits of the SHA-256 of s, as the
// daemon names volumes and host-mount folders.
func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:volumeNameLen]
}

// validVolumeName tells if s is 16 lower-case hex digits.
func validVolumeName(s string) bool {
	if len(s) != volumeNameLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validHostMountID tells if s is two volume names with "-" between them.
func validHostMountID(s string) bool {
	return len(s) == 2*volumeNameLen+1 && s[volumeNameLen] == '-' &&
		validVolumeName(s[:volumeNameLen]) && validVolumeName(s[volumeNameLen+1:])
}

func cloneVolume(v api.Volume) api.Volume {
	c := v
	if v.Owner != nil {
		c.Owner = ptr(*v.Owner)
	}
	if v.SizeBytes != nil {
		c.SizeBytes = ptr(*v.SizeBytes)
	}
	if v.UsedBytes != nil {
		c.UsedBytes = ptr(*v.UsedBytes)
	}
	if v.CreatedAt != nil {
		c.CreatedAt = ptr(*v.CreatedAt)
	}
	return c
}

func cloneHostMount(h api.HostMount) api.HostMount {
	c := h
	if h.SizeBytes != nil {
		c.SizeBytes = ptr(*h.SizeBytes)
	}
	if h.InUse != nil {
		c.InUse = ptr(*h.InUse)
	}
	return c
}
