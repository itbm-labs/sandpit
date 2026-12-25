package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// Kit volumes (volume@1).
//
// A kit volume is a folder on the host that a sandbox mounts at a guest
// path. Sandpit keeps each block volume in this folder:
//
//	VolumesDir()/local/<sandbox folder>/<name>/
//
// The record of the volume is the file <name>.json next to it:
//
//   - local is the owner scope. All sandbox names of one daemon are in
//     one owner scope.
//   - <sandbox folder> is the sandbox name (volumeSandboxDir).
//   - <name> is the volume name: the first 16 hex digits of the SHA-256
//     of the clean guest path (volumeName).
//
// The record keeps the request of the kit: the size, the mode and the kit
// that asked. A block volume stays when its sandbox goes. A new sandbox
// with the same name gets it again, when the request of its kits matches
// the record (checkVolumeConfigs). Only RemoveVolume deletes a volume and
// its record. A volume that the kits do not ask for any more stays, but
// the sandbox does not mount it.
//
// A tmpfs volume (tmpfs: true) is a folder in the runtime folder of the
// daemon: <runtime>/kit-tmpfs/<sandbox ID>/<name>/. Each start makes it
// empty, and each stop deletes it. It has no record. On most Linux hosts
// the runtime folder is a tmpfs, so the data stays in RAM.
//
// A size is advisory: Sandpit keeps it and shows it, but does not enforce
// it. A block volume uses the disk space of the data folder of the daemon.
//
// Durability: a block volume is a folder on the disk of the host, with no
// copy. When the host or its disk is lost, the volumes are lost.
//
// The guest writes the data folders, so they are untrusted. The daemon
// reads them only through os.Root, and it deletes them with the tree
// remover of a driver or with os.RemoveAll. Neither follows a symbolic
// link.
//
// The order of the steps makes sure that a crash never looks like lost
// data, and that lost data is never hidden:
//
//   - A new volume: first the data folder, then the record. A data folder
//     with no record was never mounted, so the next start replaces it.
//   - A removal: first the record, then the data folder.
//   - A record with no data folder is lost data. The start fails, and the
//     user removes the volume to start again with empty storage.

// Limits and names of the volume storage.
const (
	// volumeOwnerScope is the folder of the owner scope.
	volumeOwnerScope = "local"
	// volumeRecordVersion is the version of a volume or host-mount record.
	volumeRecordVersion = 1
	// maxStorageRecord is the largest record file that the daemon reads.
	maxStorageRecord = 16 << 10
	// volumeNameLen is the length of a volume name: hex digits.
	volumeNameLen = 16
	// maxVolumeSizeText is the longest size text of a record.
	maxVolumeSizeText = 64
	// maxStoragePath is the longest guest path of a volume or a host
	// mount.
	maxStoragePath = 4096
	// maxStorageIdentity is the longest kit identity of a record.
	maxStorageIdentity = 4096
	// maxUsageEntries is the largest number of entries that a disk usage
	// walk reads. A larger folder has no usage.
	maxUsageEntries = 100000
	// kitTmpfsDir is the folder of the tmpfs volumes in the runtime
	// folder.
	kitTmpfsDir = "kit-tmpfs"
	// storageTrashPrefix starts the name of a data folder that a removal
	// moved away before it deletes it.
	storageTrashPrefix = ".trash-"
	// recordSuffix ends the name of a record file.
	recordSuffix = ".json"
)

// volumeMu serialises the changes to the volume and host-mount storage of
// all managers of the process. Lock order: volumeMu, then kitMountUses.mu.
// Do not take manager.mu while you hold it.
var volumeMu sync.Mutex

// volumeRecord is the record of a block volume.
type volumeRecord struct {
	Version int `json:"version"`
	// Sandbox is the sandbox name of the volume.
	Sandbox string `json:"sandbox"`
	// Path is the clean guest path.
	Path string `json:"path"`
	// Size is the size text of the request, or empty. SizeBytes is its
	// value in bytes.
	Size      string `json:"size,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	// Mode is the mode of the request. HasMode tells that the request
	// gives one.
	Mode    uint32 `json:"mode,omitempty"`
	HasMode bool   `json:"has_mode,omitempty"`
	// Owner is the identity of the kit that asked for the volume, or
	// empty.
	Owner     string    `json:"owner,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// check checks a record of the sandbox folder dir with the volume name
// name.
func (r *volumeRecord) check(dir, name string) error {
	switch {
	case r.Version != volumeRecordVersion:
		return fmt.Errorf("version %d", r.Version)
	case validateName(r.Sandbox) != nil || volumeSandboxDir(r.Sandbox) != dir:
		return errors.New("the sandbox name does not match the folder")
	case !validGuestPath(r.Path) || volumeName(r.Path) != name:
		return errors.New("the guest path does not match the name")
	case len(r.Size) > maxVolumeSizeText || !plainRecordText(r.Size):
		return errors.New("the size text is not valid")
	case r.SizeBytes < 0 || r.Size == "" && r.SizeBytes != 0:
		return errors.New("the size is not valid")
	case r.Mode > 0o7777 || !r.HasMode && r.Mode != 0:
		return errors.New("the mode is not valid")
	case len(r.Owner) > maxStorageIdentity || !plainRecordText(r.Owner):
		return errors.New("the owner is not valid")
	}
	return nil
}

// Volume is a kit volume (volume@1).
type Volume struct {
	// Name is the volume name: 16 hex digits. It is unique for one
	// sandbox name.
	Name string
	// Sandbox is the sandbox name. The sandbox can be removed.
	Sandbox string
	// Path is the guest path.
	Path string
	// Owner is the identity of the kit that asked for the volume, or
	// empty.
	Owner string
	// Tmpfs tells that the volume is a tmpfs volume of a running sandbox.
	Tmpfs bool
	// Size is the size text of the request, or empty. SizeBytes is its
	// value in bytes. Sandpit does not enforce it.
	Size      string
	SizeBytes int64
	// UsedBytes is the disk space that the data uses on the host, or -1
	// when it is not known.
	UsedBytes int64
	// InUse tells that a running sandbox uses the volume.
	InUse     bool
	CreatedAt time.Time
}

// VolumeFilter selects volumes. An empty field selects all.
type VolumeFilter struct {
	// Sandbox is a sandbox name.
	Sandbox string
	// Name is a volume name.
	Name string
}

// Volumes returns the kit volumes: the block volumes on the host, also
// those of removed sandboxes, and the tmpfs volumes of the running
// sandboxes. A sandbox name or a volume name of f that is not valid gives
// CodeInvalid.
func (m *Manager) Volumes(ctx context.Context, f VolumeFilter) ([]Volume, error) {
	return m.impl.volumes(ctx, f)
}

// RemoveVolume removes the block volume name and its data. sandbox is the
// sandbox name of the volume. It is needed only when more than one sandbox
// name has a volume with that name. A volume that a running sandbox uses,
// and a tmpfs volume, give CodeConflict. An unknown volume gives
// CodeNotFound.
func (m *Manager) RemoveVolume(ctx context.Context, name, sandbox string) error {
	return m.impl.removeVolume(ctx, name, sandbox)
}

// volumeEntry is a block volume on the host.
type volumeEntry struct {
	name string
	rec  volumeRecord
	// dir is the sandbox folder.
	dir string
}

// data returns the data folder of the volume.
func (v volumeEntry) data() string { return filepath.Join(v.dir, v.name) }

// volumeListHint is the hint of an unknown volume.
const volumeListHint = "List the volumes with: sandpit kit volumes ls"

// checkVolumeFilter checks the sandbox name and the volume name of a
// request.
func checkVolumeFilter(name, sandbox string) *Error {
	if sandbox != "" {
		if err := validateName(sandbox); err != nil {
			return errInvalid("", "%s", err.Error())
		}
	}
	if name != "" && !validVolumeName(name) {
		return errInvalid(volumeListHint, "the volume name %q is not valid: a volume name has %d lower-case hex digits", cleanText(name, 80), volumeNameLen)
	}
	return nil
}

func (m *manager) volumes(_ context.Context, f VolumeFilter) ([]Volume, error) {
	if xerr := checkVolumeFilter(f.Name, f.Sandbox); xerr != nil {
		return nil, xerr
	}
	volumeMu.Lock()
	list, err := m.volumeEntries(f.Sandbox)
	volumeMu.Unlock()
	if err != nil {
		return nil, newError(CodeInternal, "Run: sandpit doctor", "cannot read the kit volumes: %s", cleanText(err.Error(), maxErrText))
	}
	uses := kitMountUses.of(m)
	out := []Volume{}
	for _, v := range list {
		if f.Name != "" && v.name != f.Name {
			continue
		}
		used := int64(-1)
		if n, ok := storageUsage(v.data()); ok {
			used = n
		}
		out = append(out, Volume{
			Name: v.name, Sandbox: v.rec.Sandbox, Path: v.rec.Path, Owner: v.rec.Owner,
			Size: v.rec.Size, SizeBytes: v.rec.SizeBytes, UsedBytes: used,
			InUse: uses.blockInUse(v.rec.Sandbox, v.name), CreatedAt: v.rec.CreatedAt,
		})
	}
	for _, u := range uses {
		if f.Sandbox != "" && u.sandbox != f.Sandbox {
			continue
		}
		for _, t := range u.tmpfs {
			if f.Name != "" && t.name != f.Name {
				continue
			}
			used := int64(-1)
			if n, ok := storageUsage(t.dir); ok {
				used = n
			}
			out = append(out, Volume{
				Name: t.name, Sandbox: u.sandbox, Path: t.path, Owner: t.owner, Tmpfs: true,
				Size: t.size, SizeBytes: t.sizeBytes, UsedBytes: used, InUse: true, CreatedAt: t.createdAt,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sandbox != out[j].Sandbox {
			return out[i].Sandbox < out[j].Sandbox
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

func (m *manager) removeVolume(ctx context.Context, name, sandbox string) error {
	if name == "" {
		return errInvalid(volumeListHint, "the volume name is empty")
	}
	if xerr := checkVolumeFilter(name, sandbox); xerr != nil {
		return xerr
	}
	volumeMu.Lock()
	found, err := m.findVolume(name, sandbox)
	if err != nil {
		volumeMu.Unlock()
		return newError(CodeInternal, "Run: sandpit doctor", "cannot read the kit volumes: %s", cleanText(err.Error(), maxErrText))
	}
	uses := kitMountUses.of(m)
	switch len(found) {
	case 0:
		volumeMu.Unlock()
		if sb, ok := uses.tmpfsOwner(name, sandbox); ok {
			return newError(CodeConflict, "Stop the sandbox, and the volume goes: sandpit stop "+sb,
				"the volume %s of sandbox %s is a tmpfs volume; it goes when the sandbox stops", name, sb)
		}
		if sandbox != "" {
			return newError(CodeNotFound, volumeListHint, "sandbox name %s has no volume %s", sandbox, name)
		}
		return newError(CodeNotFound, volumeListHint, "no volume %s", name)
	case 1:
	default:
		volumeMu.Unlock()
		return errInvalid("Give the sandbox name: sandpit kit volumes rm "+name+" --sandbox NAME",
			"more than one sandbox name has a volume %s", name)
	}
	v := found[0]
	if uses.blockInUse(v.rec.Sandbox, name) {
		volumeMu.Unlock()
		return newError(CodeConflict, "Stop the sandbox first: sandpit stop "+v.rec.Sandbox,
			"the volume %s of sandbox %s is in use", name, v.rec.Sandbox)
	}
	// The record goes first: see the order of the steps at the top of the
	// file.
	if err := os.Remove(filepath.Join(v.dir, name+recordSuffix)); err != nil {
		volumeMu.Unlock()
		return newError(CodeInternal, "", "cannot remove the record of volume %s: %s", name, cleanText(err.Error(), maxErrText))
	}
	trash, err := moveToTrash(v.dir, name)
	volumeMu.Unlock()
	m.log.Info("kit volume removed", "sandbox", v.rec.Sandbox, "volume", name)
	if err != nil {
		// The next start of a sandbox with this name replaces the folder,
		// because it has no record.
		if !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("cannot move the data folder of a removed volume", "volume", name, "err", cleanText(err.Error(), maxErrText))
		}
		return nil
	}
	m.dropTrash(ctx, v.dir, trash)
	return nil
}

// findVolume returns the block volumes with the name name of the sandbox
// name sandbox, or of all sandbox names when sandbox is empty. With a
// sandbox name, it also returns a volume whose record is not valid, so
// that the user can remove it: the error of a start names this removal
// (ensureVolume). The caller holds volumeMu.
func (m *manager) findVolume(name, sandbox string) ([]volumeEntry, error) {
	if sandbox == "" {
		list, err := m.volumeEntries("")
		if err != nil {
			return nil, err
		}
		var found []volumeEntry
		for _, v := range list {
			if v.name == name {
				found = append(found, v)
			}
		}
		return found, nil
	}
	v, err := m.readVolumeEntry(sandbox, name)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	default:
		m.log.Warn("the record of a kit volume is not valid; the removal deletes it", "sandbox", sandbox, "volume", name, "err", cleanText(err.Error(), maxErrText))
		v.rec = volumeRecord{Sandbox: sandbox}
	}
	return []volumeEntry{v}, nil
}

// volumeEntries reads the records of the block volumes of the sandbox name
// sandbox, or of all sandbox names when sandbox is empty. It skips a
// record that is not valid, with a warning in the log. The caller holds
// volumeMu.
func (m *manager) volumeEntries(sandbox string) ([]volumeEntry, error) {
	base := filepath.Join(m.paths.VolumesDir(), volumeOwnerScope)
	var dirs []string
	if sandbox != "" {
		dirs = []string{volumeSandboxDir(sandbox)}
	} else {
		ents, err := os.ReadDir(base)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				dirs = append(dirs, e.Name())
			}
		}
	}
	var out []volumeEntry
	for _, d := range dirs {
		dir := filepath.Join(base, d)
		names, err := recordNames(dir)
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			var rec volumeRecord
			err := readRecord(filepath.Join(dir, n+recordSuffix), &rec)
			if err == nil {
				err = rec.check(d, n)
			}
			if err != nil {
				m.log.Warn("a kit volume record is not valid; the daemon skips it", "volume", n, "err", cleanText(err.Error(), maxErrText))
				continue
			}
			out = append(out, volumeEntry{name: n, rec: rec, dir: dir})
		}
	}
	return out, nil
}

// readVolumeEntry reads the record of the volume name of the sandbox name
// sandbox. A volume with no record gives an error that wraps
// fs.ErrNotExist. The caller holds volumeMu.
func (m *manager) readVolumeEntry(sandbox, name string) (volumeEntry, error) {
	d := volumeSandboxDir(sandbox)
	v := volumeEntry{name: name, dir: filepath.Join(m.paths.VolumesDir(), volumeOwnerScope, d)}
	if err := readRecord(filepath.Join(v.dir, name+recordSuffix), &v.rec); err != nil {
		return v, err
	}
	if err := v.rec.check(d, name); err != nil {
		return v, err
	}
	return v, nil
}

// ensureVolume gives the block volume of the request r of the sandbox name
// sandbox, and returns its data folder. It reattaches a volume that has a
// record, with its contents and its permissions. Otherwise it makes a new,
// empty data folder with the mode of r, then the record. The caller holds
// volumeMu and checked r against the record (checkVolumeConfigs).
func (m *manager) ensureVolume(ctx context.Context, sandbox string, r kits.VolumeRequest, now time.Time) (string, error) {
	name := volumeName(r.Path)
	v, err := m.readVolumeEntry(sandbox, name)
	switch {
	case err == nil:
		fi, serr := os.Lstat(v.data())
		if serr == nil && fi.IsDir() {
			return v.data(), nil
		}
		return "", &Error{
			Code:    CodeConflict,
			Message: fmt.Sprintf("the data of volume %s of sandbox %s is missing on the host", name, sandbox),
			Hint:    "Remove the volume to start again with empty storage: sandpit kit volumes rm " + name + " --sandbox " + sandbox,
		}
	case !errors.Is(err, fs.ErrNotExist):
		return "", &Error{
			Code:    CodeConflict,
			Message: fmt.Sprintf("the record of volume %s of sandbox %s is not valid: %s", name, sandbox, cleanText(err.Error(), maxErrText)),
			Hint:    "Remove the volume to start again with empty storage: sandpit kit volumes rm " + name + " --sandbox " + sandbox,
		}
	}
	if err := os.MkdirAll(v.dir, 0o700); err != nil {
		return "", err
	}
	// A data folder with no record was never mounted.
	if err := m.discardStorageDir(ctx, v.dir, name); err != nil {
		return "", err
	}
	if err := m.makeStorageDir(v.data(), r.HasMode, r.Mode); err != nil {
		return "", err
	}
	rec := volumeRecord{
		Version: volumeRecordVersion, Sandbox: sandbox, Path: r.Path, Size: r.Size, SizeBytes: r.SizeBytes,
		Mode: r.Mode, HasMode: r.HasMode, Owner: kitIdentityOf(r.Kit), CreatedAt: now.UTC(),
	}
	if !rec.HasMode {
		rec.Mode = 0
	}
	if rec.Size == "" {
		rec.SizeBytes = 0
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	if err := writeFileAtomic(filepath.Join(v.dir, name+recordSuffix), data); err != nil {
		return "", err
	}
	return v.data(), nil
}

// kitIdentityOf returns the identity of the kit reference ref, or empty.
func kitIdentityOf(ref string) string {
	if ref == "" {
		return ""
	}
	id, err := kits.KitIdentity(ref)
	if err != nil || len(id) > maxStorageIdentity {
		return ""
	}
	return id
}

// keptVolumes returns the names of the block volumes of the sandbox name
// sandbox.
func (m *manager) keptVolumes(sandbox string) []string {
	volumeMu.Lock()
	list, err := m.volumeEntries(sandbox)
	volumeMu.Unlock()
	if err != nil {
		m.log.Warn("cannot read the kit volumes of a sandbox", "sandbox", sandbox, "err", cleanText(err.Error(), maxErrText))
		return nil
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, v.name)
	}
	slices.Sort(out)
	return out
}

// tmpfsRoot returns the folder of the tmpfs volumes of the sandbox id.
func (m *manager) tmpfsRoot(id string) string {
	return filepath.Join(m.paths.RuntimeDir, kitTmpfsDir, id)
}

// freshTmpfs makes the tmpfs volume name of the sandbox id empty, with the
// mode of r, and returns its folder. The caller holds volumeMu.
func (m *manager) freshTmpfs(ctx context.Context, id string, r kits.VolumeRequest) (string, error) {
	root := m.tmpfsRoot(id)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	name := volumeName(r.Path)
	dir := filepath.Join(root, name)
	if err := m.discardStorageDir(ctx, root, name); err != nil {
		return "", err
	}
	if err := m.makeStorageDir(dir, r.HasMode, r.Mode); err != nil {
		return "", err
	}
	return dir, nil
}

// dropTmpfs deletes the tmpfs volumes of the sandbox id, also those of a
// daemon of an earlier version with another runtime folder.
func (m *manager) dropTmpfs(ctx context.Context, id string) {
	roots := []string{m.tmpfsRoot(id)}
	for _, d := range m.paths.Earlier {
		if paths.CheckRuntimeDir(d) == nil {
			roots = append(roots, filepath.Join(d, kitTmpfsDir, id))
		}
	}
	for _, root := range roots {
		if _, err := os.Lstat(root); err != nil {
			continue
		}
		if err := m.removeStorageTree(ctx, root); err != nil {
			m.log.Warn("cannot delete the tmpfs volumes of a sandbox", "id", id, "err", cleanText(err.Error(), maxErrText))
		}
	}
}

// volumeName returns the volume name of the clean guest path p.
func volumeName(p string) string { return shortHash(p) }

// shortHash returns the first 16 hex digits of the SHA-256 of s.
func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:volumeNameLen]
}

// validVolumeName tells if s is a volume name: 16 lower-case hex digits.
func validVolumeName(s string) bool {
	if len(s) != volumeNameLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// volumeSandboxDir returns the folder name of the volumes of the sandbox
// name name. Each upper-case letter becomes "_" and the lower-case letter,
// so that two names that differ only in case get two folders on a file
// system that ignores case. A name whose first part is a device name of
// Windows, for example "nul", gets "-" in front. No sandbox name has "_"
// or a "-" at the start, so two names never get the same folder.
func volumeSandboxDir(name string) string {
	var b strings.Builder
	first, _, _ := strings.Cut(name, ".")
	if windowsDeviceName(first) {
		b.WriteByte('-')
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'A' && c <= 'Z' {
			b.WriteByte('_')
			b.WriteByte(c - 'A' + 'a')
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// windowsDeviceName tells if s is a device name of Windows, in any case.
func windowsDeviceName(s string) bool {
	s = strings.ToLower(s)
	switch s {
	case "con", "prn", "aux", "nul":
		return true
	}
	if len(s) == 4 && (strings.HasPrefix(s, "com") || strings.HasPrefix(s, "lpt")) && s[3] >= '0' && s[3] <= '9' {
		return true
	}
	return false
}

// validGuestPath tells if p is a clean, absolute guest path other than /,
// of valid text with no control character.
func validGuestPath(p string) bool {
	return strings.HasPrefix(p, "/") && p != "/" && len(p) <= maxStoragePath && path.Clean(p) == p && plainRecordText(p)
}

// plainRecordText tells if s is valid UTF-8 with no control character.
func plainRecordText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return false
		}
	}
	return true
}

// guestWithin tells if the clean guest path p is base or is in base.
func guestWithin(p, base string) bool {
	return p == base || base == "/" || strings.HasPrefix(p, base+"/")
}

// recordNames returns the names of the records in the folder dir, with no
// suffix. A missing folder has none.
func recordNames(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		n, ok := strings.CutSuffix(e.Name(), recordSuffix)
		if ok && e.Type().IsRegular() && validVolumeName(n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// readRecord reads the record file p into v. It reads at most
// maxStorageRecord bytes, and refuses a file that is not a regular file,
// also a symbolic link. A missing record gives an error that wraps
// fs.ErrNotExist.
func readRecord(p string, v any) error {
	lfi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !lfi.Mode().IsRegular() {
		return errors.New("the record is not a regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	// The file must be the file that Lstat found: a link that takes its
	// place between the two calls is refused.
	if !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
		return errors.New("the record is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStorageRecord+1))
	if err != nil {
		return err
	}
	if len(data) > maxStorageRecord {
		return errors.New("the record is too large")
	}
	return json.Unmarshal(data, v)
}

// makeStorageDir makes the new, empty root folder dir of a volume or a host
// mount. With hasMode, it gets the mode of the request. A root daemon on
// Linux gives the folder to the agent user (uid 1000), and without a mode
// it gets 0755. Otherwise, a folder with no mode gets 0777, so that each
// guest user can write to it: the user IDs of the guest are not the IDs of
// the host. The folders above it have mode 0700, so no other host user can
// reach it.
func (m *manager) makeStorageDir(dir string, hasMode bool, mode uint32) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	chown, perm := storageDirAccess(hostOS, m.uid)
	if chown {
		if err := os.Lchown(dir, guestproto.DefaultAgentUID, guestproto.DefaultAgentGID); err != nil {
			return err
		}
	}
	if hasMode {
		perm = fileModeOf(mode)
	}
	// Chmod comes after Lchown, because a change of the owner can clear
	// the setuid and setgid bits.
	return os.Chmod(dir, perm)
}

// storageDirAccess returns how makeStorageDir gives a new root folder to
// the guest, for a daemon with the user ID uid on the host system goos.
// chown tells to give the folder to the agent user, and perm is the mode
// of a folder whose request gives no mode.
func storageDirAccess(goos string, uid int) (chown bool, perm os.FileMode) {
	if goos == "linux" && uid == 0 {
		return true, 0o755
	}
	return false, 0o777
}

// discardStorageDir deletes the entry name of the folder dir, when there
// is one. The entry first gets a trash name, so that a new folder can take
// its name at once.
func (m *manager) discardStorageDir(ctx context.Context, dir, name string) error {
	if _, err := os.Lstat(filepath.Join(dir, name)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	trash, err := moveToTrash(dir, name)
	if err != nil {
		return err
	}
	if err := m.removeStorageTree(ctx, trash); err != nil {
		m.log.Warn("cannot delete an old storage folder; the next removal tries again", "err", cleanText(err.Error(), maxErrText))
	}
	return nil
}

// fileModeOf converts an octal mode of a kit (at most 07777) to an
// os.FileMode.
func fileModeOf(mode uint32) os.FileMode {
	perm := os.FileMode(mode & 0o777)
	if mode&0o4000 != 0 {
		perm |= os.ModeSetuid
	}
	if mode&0o2000 != 0 {
		perm |= os.ModeSetgid
	}
	if mode&0o1000 != 0 {
		perm |= os.ModeSticky
	}
	return perm
}

// moveToTrash renames the entry name of the folder dir to a new trash name
// in dir, and returns the new path.
func moveToTrash(dir, name string) (string, error) {
	trash := filepath.Join(dir, storageTrashPrefix+name+"-"+randHex(4))
	if err := os.Rename(filepath.Join(dir, name), trash); err != nil {
		return "", err
	}
	return trash, nil
}

// dropTrash deletes the trash folder trash and each other trash folder of
// dir that an earlier removal left, then dir itself when it is empty. The
// caller does not hold volumeMu.
func (m *manager) dropTrash(ctx context.Context, dir, trash string) {
	if err := m.removeStorageTree(ctx, trash); err != nil {
		m.log.Warn("cannot delete a removed storage folder; the next removal tries again", "err", cleanText(err.Error(), maxErrText))
		return
	}
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), storageTrashPrefix) {
				_ = m.removeStorageTree(ctx, filepath.Join(dir, e.Name()))
			}
		}
	}
	// A start can make a new volume or host-mount folder in dir at the
	// same time (ensureVolume, ensureHostMount). The start holds volumeMu
	// from the creation of dir to the creation of the folder in it, so dir
	// goes only under volumeMu.
	volumeMu.Lock()
	_ = os.Remove(dir)
	volumeMu.Unlock()
}

// removeStorageTree deletes the folder dir and its contents. The guest can
// make files there with user IDs that the daemon cannot remove, so a
// driver with a tree remover does the work when it can. Otherwise, or when
// it fails, os.RemoveAll does it.
func (m *manager) removeStorageTree(ctx context.Context, dir string) error {
	names := make([]string, 0, len(m.drivers))
	for n := range m.drivers {
		names = append(names, n)
	}
	slices.Sort(names)
	// The built-in backends first: the folder is on the host, and a
	// driver plug-in does not know the user IDs of another backend.
	slices.SortStableFunc(names, func(a, b string) int {
		switch ba, bb := builtinBackend(a), builtinBackend(b); {
		case ba && !bb:
			return -1
		case !ba && bb:
			return 1
		}
		return 0
	})
	for _, n := range names {
		if tr, ok := m.drivers[n].(treeRemover); ok {
			if err := tr.RemoveTree(ctx, dir); err == nil {
				return nil
			}
			break
		}
	}
	return os.RemoveAll(dir)
}

// storageUsage is folderUsage for a folder of at most maxUsageEntries
// entries.
func storageUsage(dir string) (int64, bool) {
	return folderUsage(context.Background(), dir, maxUsageEntries)
}

// folderUsage returns the bytes of the regular files in the folder dir. It
// reads the folder through os.Root, so it never leaves dir. A folder that it
// cannot read in full, or with more than maxEntries entries, gives false.
func folderUsage(ctx context.Context, dir string, maxEntries int) (int64, bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, false
	}
	defer root.Close()
	var total int64
	entries := 0
	complete := true
	err = fs.WalkDir(root.FS(), ".", func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			complete = false
			return fs.SkipAll
		}
		entries++
		if entries > maxEntries || ctx.Err() != nil {
			complete = false
			return fs.SkipAll
		}
		if d.Type().IsRegular() {
			fi, err := d.Info()
			if err != nil {
				complete = false
				return fs.SkipAll
			}
			total += fi.Size()
		}
		return nil
	})
	if err != nil || !complete {
		return 0, false
	}
	return total, true
}
