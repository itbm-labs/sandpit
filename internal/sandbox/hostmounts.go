package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/kits"
)

// Host mounts of kits (host-mount@1).
//
// A host mount is a folder on the host that all sandboxes of one kit share.
// The kit gives only the guest path. The daemon chooses the folder:
//
//	HostMountsDir()/<kit folder>/<name>/
//
// The record of the folder is the file <name>.json next to it:
//
//   - <kit folder> is the first 16 hex digits of the SHA-256 of the kit
//     identity (kits.KitIdentity): the repository of a registry kit, or
//     "oci-layout:" and the folder of a kit in an OCI layout. The tag and
//     the digest are not part of it, so an update of the kit keeps the
//     folder. Another kit cannot claim the identity.
//   - <name> is the first 16 hex digits of the SHA-256 of the clean guest
//     path, as for a volume.
//
// The ID of a host mount is "<kit folder>-<name>". A new folder gets the
// mode of the request; an existing folder keeps its permissions and its
// contents. The folder stays when the sandboxes go. Only RemoveHostMount
// deletes it, and it refuses a folder that a running sandbox uses.
//
// The data folder is untrusted, as the data folder of a volume is: see
// volumes.go.

// hostMountIDLen is the length of a host-mount ID.
const hostMountIDLen = 2*volumeNameLen + 1

// hostMountRecord is the record of a host-mount folder.
type hostMountRecord struct {
	Version int `json:"version"`
	// Identity is the identity of the kit that owns the folder.
	Identity string `json:"identity"`
	// Path is the clean guest path.
	Path string `json:"path"`
	// Mode is the mode of the request that made the folder. HasMode
	// tells that the request gave one.
	Mode      uint32    `json:"mode,omitempty"`
	HasMode   bool      `json:"has_mode,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// check checks a record of the kit folder dir with the name name.
func (r *hostMountRecord) check(dir, name string) error {
	switch {
	case r.Version != volumeRecordVersion:
		return fmt.Errorf("version %d", r.Version)
	case r.Identity == "" || len(r.Identity) > maxStorageIdentity || !plainRecordText(r.Identity) || shortHash(r.Identity) != dir:
		return errors.New("the kit identity does not match the folder")
	case !validGuestPath(r.Path) || volumeName(r.Path) != name:
		return errors.New("the guest path does not match the name")
	case r.Mode > 0o7777 || !r.HasMode && r.Mode != 0:
		return errors.New("the mode is not valid")
	}
	return nil
}

// HostMount is a host-mount folder of a kit (host-mount@1).
type HostMount struct {
	// ID is "<kit folder>-<name>": two groups of 16 hex digits.
	ID string
	// Identity is the identity of the kit that owns the folder.
	Identity string
	// Path is the guest path.
	Path string
	// HostPath is the folder on the host.
	HostPath string
	// SizeBytes is the disk space that the folder uses, or -1 when it is
	// not known.
	SizeBytes int64
	// InUse tells that a running sandbox uses the folder.
	InUse     bool
	CreatedAt time.Time
}

// HostMounts returns the host-mount folders of kits. A ref that is not
// empty selects the folders of the identity of that kit reference
// (kits.KitIdentity). A ref that is not valid gives CodeInvalid.
func (m *Manager) HostMounts(ctx context.Context, ref string) ([]HostMount, error) {
	return m.impl.hostMounts(ctx, ref)
}

// RemoveHostMount removes the host-mount folder id and its contents. A
// folder that a running sandbox uses gives CodeConflict. An unknown folder
// gives CodeNotFound.
func (m *Manager) RemoveHostMount(ctx context.Context, id string) error {
	return m.impl.removeHostMount(ctx, id)
}

// hostMountEntry is a host-mount folder on the host.
type hostMountEntry struct {
	name string
	rec  hostMountRecord
	// dir is the kit folder.
	dir string
}

func (h hostMountEntry) id() string   { return filepath.Base(h.dir) + "-" + h.name }
func (h hostMountEntry) data() string { return filepath.Join(h.dir, h.name) }

// hostMountListHint is the hint of an unknown host-mount folder.
const hostMountListHint = "List the host-mount folders with: sandpit kit host-mounts ls"

func (m *manager) hostMounts(_ context.Context, ref string) ([]HostMount, error) {
	identity := ""
	if ref = strings.TrimSpace(ref); ref != "" {
		id, err := kits.KitIdentity(ref)
		if err != nil {
			return nil, grantKitError(err)
		}
		identity = id
	}
	volumeMu.Lock()
	list, err := m.hostMountEntries()
	volumeMu.Unlock()
	if err != nil {
		return nil, newError(CodeInternal, "Run: sandpit doctor", "cannot read the host-mount folders: %s", cleanText(err.Error(), maxErrText))
	}
	uses := kitMountUses.of(m)
	out := []HostMount{}
	for _, h := range list {
		if identity != "" && h.rec.Identity != identity {
			continue
		}
		size := int64(-1)
		if n, ok := storageUsage(h.data()); ok {
			size = n
		}
		out = append(out, HostMount{
			ID: h.id(), Identity: h.rec.Identity, Path: h.rec.Path, HostPath: h.data(),
			SizeBytes: size, InUse: uses.hostInUse(h.id()), CreatedAt: h.rec.CreatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Identity != out[j].Identity {
			return out[i].Identity < out[j].Identity
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

func (m *manager) removeHostMount(ctx context.Context, id string) error {
	kitDir, name, ok := parseHostMountID(id)
	if !ok {
		return errInvalid(hostMountListHint, "the host-mount ID %q is not valid: it has two groups of %d lower-case hex digits with a hyphen between them", cleanText(id, 80), volumeNameLen)
	}
	volumeMu.Lock()
	h, err := m.readHostMountEntry(kitDir, name)
	if errors.Is(err, fs.ErrNotExist) {
		volumeMu.Unlock()
		return newError(CodeNotFound, hostMountListHint, "no host-mount folder %s", id)
	}
	if err != nil {
		// The removal deletes a record that is not valid too: the error of
		// a start names this removal (ensureHostMount).
		m.log.Warn("the record of a host-mount folder is not valid; the removal deletes it", "id", id, "err", cleanText(err.Error(), maxErrText))
	}
	if kitMountUses.of(m).hostInUse(id) {
		volumeMu.Unlock()
		return newError(CodeConflict, "Stop the sandboxes of the kit first. List them with: sandpit ls",
			"the host-mount folder %s is in use", id)
	}
	if err := os.Remove(filepath.Join(h.dir, name+recordSuffix)); err != nil {
		volumeMu.Unlock()
		return newError(CodeInternal, "", "cannot remove the record of host-mount folder %s: %s", id, cleanText(err.Error(), maxErrText))
	}
	trash, err := moveToTrash(h.dir, name)
	volumeMu.Unlock()
	m.log.Info("kit host-mount folder removed", "id", id)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("cannot move a removed host-mount folder", "id", id, "err", cleanText(err.Error(), maxErrText))
		}
		return nil
	}
	m.dropTrash(ctx, h.dir, trash)
	return nil
}

// hostMountEntries reads the records of all host-mount folders. It skips a
// record that is not valid, with a warning in the log. The caller holds
// volumeMu.
func (m *manager) hostMountEntries() ([]hostMountEntry, error) {
	base := m.paths.HostMountsDir()
	ents, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []hostMountEntry
	for _, e := range ents {
		if !e.IsDir() || !validVolumeName(e.Name()) {
			continue
		}
		dir := filepath.Join(base, e.Name())
		names, err := recordNames(dir)
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			h, err := m.readHostMountEntry(e.Name(), n)
			if err != nil {
				m.log.Warn("a host-mount record is not valid; the daemon skips it", "id", e.Name()+"-"+n, "err", cleanText(err.Error(), maxErrText))
				continue
			}
			out = append(out, h)
		}
	}
	return out, nil
}

// readHostMountEntry reads the record name of the kit folder kitDir. A
// folder with no record gives an error that wraps fs.ErrNotExist. The
// caller holds volumeMu.
func (m *manager) readHostMountEntry(kitDir, name string) (hostMountEntry, error) {
	h := hostMountEntry{name: name, dir: filepath.Join(m.paths.HostMountsDir(), kitDir)}
	if err := readRecord(filepath.Join(h.dir, name+recordSuffix), &h.rec); err != nil {
		return h, err
	}
	if err := h.rec.check(kitDir, name); err != nil {
		return h, err
	}
	return h, nil
}

// ensureHostMount gives the host-mount folder of the request r, and
// returns its ID and its folder. An existing folder keeps its contents and
// its permissions. A new folder gets the mode of r. The caller holds
// volumeMu.
func (m *manager) ensureHostMount(ctx context.Context, r kits.HostMountRequest, now time.Time) (string, string, error) {
	identity, err := kits.KitIdentity(r.Kit)
	if err != nil {
		return "", "", err
	}
	kitDir, name := shortHash(identity), volumeName(r.Path)
	h, err := m.readHostMountEntry(kitDir, name)
	badRecord := func(msg string) error {
		return &Error{
			Code:    CodeConflict,
			Message: fmt.Sprintf("the record of host-mount folder %s is not valid: %s", h.id(), msg),
			Hint:    "Remove the folder to start again with empty storage: sandpit kit host-mounts rm " + h.id(),
		}
	}
	switch {
	case err == nil:
		if h.rec.Identity != identity || h.rec.Path != r.Path {
			return "", "", badRecord("it names another kit or path")
		}
		if fi, err := os.Lstat(h.data()); err == nil && fi.IsDir() {
			return h.id(), h.data(), nil
		}
		// The user deleted the folder on the host: a new one comes.
		if err := m.discardStorageDir(ctx, h.dir, name); err != nil {
			return "", "", err
		}
		if err := m.makeStorageDir(h.data(), r.HasMode, r.Mode); err != nil {
			return "", "", err
		}
		return h.id(), h.data(), nil
	case !errors.Is(err, fs.ErrNotExist):
		return "", "", badRecord(cleanText(err.Error(), maxErrText))
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return "", "", err
	}
	// A folder with no record was never mounted.
	if err := m.discardStorageDir(ctx, h.dir, name); err != nil {
		return "", "", err
	}
	if err := m.makeStorageDir(h.data(), r.HasMode, r.Mode); err != nil {
		return "", "", err
	}
	rec := hostMountRecord{Version: volumeRecordVersion, Identity: identity, Path: r.Path, Mode: r.Mode, HasMode: r.HasMode, CreatedAt: now.UTC()}
	if !rec.HasMode {
		rec.Mode = 0
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return "", "", err
	}
	if err := writeFileAtomic(filepath.Join(h.dir, name+recordSuffix), data); err != nil {
		return "", "", err
	}
	return h.id(), h.data(), nil
}

// hostMountID returns the ID of the host-mount folder of the kit identity
// identity at the guest path p.
func hostMountID(identity, p string) string {
	return shortHash(identity) + "-" + volumeName(p)
}

// parseHostMountID splits a host-mount ID into the kit folder and the name.
func parseHostMountID(id string) (kitDir, name string, ok bool) {
	if len(id) != hostMountIDLen || id[volumeNameLen] != '-' {
		return "", "", false
	}
	kitDir, name = id[:volumeNameLen], id[volumeNameLen+1:]
	if !validVolumeName(kitDir) || !validVolumeName(name) {
		return "", "", false
	}
	return kitDir, name, true
}
