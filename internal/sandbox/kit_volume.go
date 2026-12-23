package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// The handler of volume@1 and host-mount@1.
//
// The storage is in volumes.go (volume@1) and hostmounts.go
// (host-mount@1). Both are folders on the host that the sandbox gets as
// bind mounts through backend.Spec.Mounts, after the mounts of the
// sandbox, parent before child. A kit never names a host path.
//
// The handler:
//
//   - Prepare and Recreate: check the requests before a create or a
//     recreate changes anything. A kit path must not be at or over a mount
//     of the sandbox, must not overlap a shadow folder, and must not be in
//     the workspace of a sandbox in review or clone mode. A request must
//     match the kept storage at its path (checkVolumeConfigs): the same
//     size, mode and tmpfs setting. The error names the path and the
//     setting.
//   - Phase: before the guest boots, make the storage (a new block volume
//     or host-mount folder gets its mode, a kept one keeps its contents and
//     permissions, and each tmpfs volume starts empty), and record that
//     the sandbox uses it. The start puts the mounts in the spec
//     (kitStorageMounts).
//   - Stopped and Removed: the storage is not in use any more, and the
//     tmpfs volumes go.
//   - Recovered: a new daemon records the storage of a running sandbox as
//     in use again.
//
// A block volume and a host-mount folder stay when the sandbox goes. The
// removal of a sandbox gives a warning that names the volumes that stay
// (kitStorageRemoved).
//
// The guest paths come from the kits, after the arguments of the kits. An
// error gives a path only with the argument values replaced
// (kitPathText).

func init() { registerKitHandler(kitVolumeHandler{}) }

// kitVolumeHandler is the kit handler of volume@1 and host-mount@1.
type kitVolumeHandler struct{}

func (kitVolumeHandler) Types() []string {
	return []string{spec.CapabilityVolume, spec.CapabilityHostMount}
}

func (kitVolumeHandler) Prepare(_ context.Context, kc *kitCreate) error {
	return kc.m.checkKitStorage(kc.sb, kc.tr, kc.comp, nil)
}

// Recreate checks the new requests against the kept storage and against
// the requests of the old kits: a tmpfs volume of the old kits is still
// selected, so a block volume at its path is refused too. It changes
// nothing: the start after the recreate makes the storage.
func (kitVolumeHandler) Recreate(_ context.Context, kc *kitCreate, st *kits.KitState) error {
	return kc.m.checkKitStorage(kc.sb, kc.tr, kc.comp, oldVolumeRequests(kc, st))
}

func (kitVolumeHandler) Phase(ctx context.Context, kr *kitRun, _ string) error {
	if kitMountUses.ready(kr) {
		// The second policy step of the same start.
		return nil
	}
	return kr.m.mountKitStorage(ctx, kr)
}

func (kitVolumeHandler) Started(context.Context, *entry) error { return nil }

func (kitVolumeHandler) Stopped(e *entry) { releaseKitStorage(e) }

func (kitVolumeHandler) Removed(e *entry) { releaseKitStorage(e) }

// Recovered records the storage of a running sandbox as in use. The
// folders are mounted already, so it changes nothing on the host.
func (kitVolumeHandler) Recovered(_ context.Context, e *entry) error {
	// kitRecovered sets e.kitRun before it calls the handlers, in the same
	// goroutine, and the caller holds the operation lock of e.
	kr := e.kitRun
	if kr == nil {
		return newError(CodeInternal, "", "the kits of a recovered sandbox have no restored state")
	}
	u := &kitMountUse{m: kr.m, kr: kr, sandbox: kr.sb.Name, id: kr.sb.ID}
	for _, v := range kr.tr.Volumes {
		name := volumeName(v.Path)
		if v.Tmpfs {
			dir := filepath.Join(kr.m.tmpfsRoot(kr.sb.ID), name)
			u.tmpfs = append(u.tmpfs, tmpfsUse{name: name, path: v.Path, owner: kitIdentityOf(v.Kit), size: v.Size, sizeBytes: v.SizeBytes, dir: dir, createdAt: kr.sb.StartedAt})
			continue
		}
		u.volumes = append(u.volumes, name)
	}
	for _, h := range kr.tr.HostMounts {
		if id, err := kits.KitIdentity(h.Kit); err == nil {
			u.hosts = append(u.hosts, hostMountID(id, h.Path))
		}
	}
	kitMountUses.set(e, u)
	return nil
}

// kitMountUse is the storage that one start of a sandbox uses. It does not
// change after kitMountUses.set.
type kitMountUse struct {
	m  *manager
	kr *kitRun
	// sandbox is the name and id the ID of the sandbox.
	sandbox, id string
	// volumes are the names of the block volumes.
	volumes []string
	// tmpfs are the tmpfs volumes.
	tmpfs []tmpfsUse
	// hosts are the IDs of the host-mount folders.
	hosts []string
	// mounts are the mounts of the storage, parent before child.
	mounts []backend.Mount
}

// tmpfsUse is a tmpfs volume of a running sandbox.
type tmpfsUse struct {
	name, path, owner, size string
	sizeBytes               int64
	dir                     string
	createdAt               time.Time
}

// kitMountUses holds the storage of the sandboxes that run or start, for
// all managers of the process.
var kitMountUses = &kitUseTable{use: map[*entry]*kitMountUse{}}

// kitUseTable is a table of kitMountUse by entry.
type kitUseTable struct {
	mu  sync.Mutex
	use map[*entry]*kitMountUse
}

func (t *kitUseTable) set(e *entry, u *kitMountUse) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.use[e] = u
}

// take removes the storage of e from the table, and returns it or nil.
func (t *kitUseTable) take(e *entry) *kitMountUse {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[e]
	delete(t.use, e)
	return u
}

// ready tells if the table has the storage of the start kr.
func (t *kitUseTable) ready(kr *kitRun) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[kr.e]
	return u != nil && u.kr == kr
}

// mounts returns the mounts of the start kr, or nil.
func (t *kitUseTable) mounts(kr *kitRun) []backend.Mount {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[kr.e]
	if u == nil || u.kr != kr {
		return nil
	}
	return slices.Clone(u.mounts)
}

// of returns the storage in use of the manager m.
func (t *kitUseTable) of(m *manager) kitUseList {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out kitUseList
	for _, u := range t.use {
		if u.m == m {
			out = append(out, u)
		}
	}
	return out
}

// kitUseList is the storage in use of one manager.
type kitUseList []*kitMountUse

// blockInUse tells if a sandbox with the name sandbox uses the block
// volume name.
func (l kitUseList) blockInUse(sandbox, name string) bool {
	for _, u := range l {
		if u.sandbox == sandbox && slices.Contains(u.volumes, name) {
			return true
		}
	}
	return false
}

// tmpfsOwner returns the sandbox name of the tmpfs volume name. A sandbox
// that is not empty selects only that sandbox name.
func (l kitUseList) tmpfsOwner(name, sandbox string) (string, bool) {
	for _, u := range l {
		if sandbox != "" && u.sandbox != sandbox {
			continue
		}
		for _, t := range u.tmpfs {
			if t.name == name {
				return u.sandbox, true
			}
		}
	}
	return "", false
}

// hostInUse tells if a sandbox uses the host-mount folder id.
func (l kitUseList) hostInUse(id string) bool {
	for _, u := range l {
		if slices.Contains(u.hosts, id) {
			return true
		}
	}
	return false
}

// kitStorageMounts returns the mounts of the kit storage of the start kr,
// for the backend spec. It is nil when the kits of kr ask for no storage.
func kitStorageMounts(kr *kitRun) []backend.Mount {
	if kr == nil {
		return nil
	}
	return kitMountUses.mounts(kr)
}

// releaseKitStorage records that e uses no storage any more, and deletes
// its tmpfs volumes.
func releaseKitStorage(e *entry) {
	u := kitMountUses.take(e)
	if u == nil || len(u.tmpfs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	u.m.dropTmpfs(ctx, u.id)
}

// kitStorageRemoved runs when the sandbox sb goes. It deletes the tmpfs
// volumes that are left, and returns a warning that names the block
// volumes of the sandbox name, which stay.
func (m *manager) kitStorageRemoved(ctx context.Context, sb *Sandbox) []string {
	m.dropTmpfs(ctx, sb.ID)
	names := m.keptVolumes(sb.Name)
	if len(names) == 0 {
		return nil
	}
	const maxNames = 8
	list := strings.Join(names[:min(len(names), maxNames)], ", ")
	if len(names) > maxNames {
		list += fmt.Sprintf(" and %d more", len(names)-maxNames)
	}
	return []string{fmt.Sprintf("The kit volumes of sandbox %s stay on the host: %s. A new sandbox with the name %s gets them again. "+
		"List them with: sandpit kit volumes ls --sandbox %s. Remove one with: sandpit kit volumes rm VOLUME --sandbox %s",
		sb.Name, list, sb.Name, sb.Name, sb.Name)}
}

// mountKitStorage makes the storage of the start kr and records it as in
// use (see the comment at the top of the file).
func (m *manager) mountKitStorage(ctx context.Context, kr *kitRun) error {
	sb, tr := kr.sb, kr.tr
	u := &kitMountUse{m: m, kr: kr, sandbox: sb.Name, id: sb.ID}
	if tr == nil || len(tr.Volumes) == 0 && len(tr.HostMounts) == 0 {
		kitMountUses.set(kr.e, u)
		return nil
	}
	if err := m.checkKitMountPaths(sb, tr, kr.comp); err != nil {
		return err
	}
	// The tmpfs volumes of an earlier start can be left when the sandbox
	// stopped while no daemon ran.
	m.dropTmpfs(ctx, sb.ID)
	now := time.Now()
	volumeMu.Lock()
	defer volumeMu.Unlock()
	if err := m.checkVolumeConfigs(sb.Name, tr.Volumes, nil, kr.comp); err != nil {
		return err
	}
	fail := func(what, p string, err error) error {
		// The start stops, so the tmpfs volumes that it made go.
		m.dropTmpfs(ctx, sb.ID)
		var xerr *Error
		if errors.As(err, &xerr) {
			return xerr
		}
		return newError(CodeInternal, "Run: sandpit doctor", "cannot make the %s at %s of sandbox %s: %s",
			what, kitPathText(p, kr.comp), sb.Name, cleanText(err.Error(), maxErrText))
	}
	for _, v := range tr.Volumes {
		var dir string
		var err error
		if v.Tmpfs {
			dir, err = m.freshTmpfs(ctx, sb.ID, v)
			if err == nil {
				u.tmpfs = append(u.tmpfs, tmpfsUse{name: volumeName(v.Path), path: v.Path, owner: kitIdentityOf(v.Kit),
					size: v.Size, sizeBytes: v.SizeBytes, dir: dir, createdAt: now.UTC()})
			}
		} else {
			dir, err = m.ensureVolume(ctx, sb.Name, v, now)
			if err == nil {
				u.volumes = append(u.volumes, volumeName(v.Path))
			}
		}
		if err != nil {
			return fail("volume", v.Path, err)
		}
		u.mounts = append(u.mounts, backend.Mount{Source: dir, Destination: v.Path})
	}
	for _, h := range tr.HostMounts {
		id, dir, err := m.ensureHostMount(ctx, h, now)
		if err != nil {
			return fail("host-mount folder", h.Path, err)
		}
		u.hosts = append(u.hosts, id)
		u.mounts = append(u.mounts, backend.Mount{Source: dir, Destination: h.Path})
	}
	// A parent is a prefix of its children, so the sort puts each parent
	// before its children.
	slices.SortFunc(u.mounts, func(a, b backend.Mount) int { return strings.Compare(a.Destination, b.Destination) })
	kitMountUses.set(kr.e, u)
	return nil
}

// checkKitStorage checks the storage requests of the translation tr for
// the sandbox sb before a create or a recreate. old are the volume
// requests of the old kits of a recreate, or nil.
func (m *manager) checkKitStorage(sb *Sandbox, tr *kits.Translation, comp *kits.Composition, old []kits.VolumeRequest) error {
	if tr == nil || len(tr.Volumes) == 0 && len(tr.HostMounts) == 0 {
		return nil
	}
	if err := m.checkKitMountPaths(sb, tr, comp); err != nil {
		return err
	}
	for _, h := range tr.HostMounts {
		if _, err := kits.KitIdentity(h.Kit); err != nil {
			return &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
				Message: "the kit of the host mount at " + kitPathText(h.Path, comp) + " has no identity: " + kitErrorText(err)}
		}
	}
	volumeMu.Lock()
	defer volumeMu.Unlock()
	return m.checkVolumeConfigs(sb.Name, tr.Volumes, old, comp)
}

// kitErrorText returns the clean message of an error of package kits.
func kitErrorText(err error) string {
	var ke *kits.Error
	if errors.As(err, &ke) {
		return cleanText(ke.Message, maxErrText)
	}
	return "the reference is not valid"
}

// checkKitMountPaths checks the guest paths of the kit storage of tr
// against the mounts, the shadow folders, the workspace and the Docker
// folder of the sandbox sb. A path in a read-write mount of a sandbox in
// direct mode is allowed: the storage hides that part of the mount in the
// guest. A path in a read-only mount is refused, because the backend would
// have to make the mount point in that host folder.
func (m *manager) checkKitMountPaths(sb *Sandbox, tr *kits.Translation, comp *kits.Composition) error {
	paths := make([]string, 0, len(tr.Volumes)+len(tr.HostMounts))
	types := make(map[string]string, len(tr.Volumes)+len(tr.HostMounts))
	for _, v := range tr.Volumes {
		paths = append(paths, v.Path)
		types[v.Path] = kits.ShortType(spec.CapabilityVolume)
	}
	for _, h := range tr.HostMounts {
		paths = append(paths, h.Path)
		types[h.Path] = kits.ShortType(spec.CapabilityHostMount)
	}
	// The gVisor backend mounts the Docker folder after the other mounts,
	// and a microVM mounts it before them, so kit storage at, over or in
	// it would hide data on each backend.
	docker := sb.Docker == nil || *sb.Docker
	refuse := func(p, format string, args ...any) error {
		return &Error{
			Code:    CodeInvalid,
			Reason:  ReasonKitInvalid,
			Message: "the kit storage at " + kitPathText(p, comp) + " of sandbox " + sb.Name + " " + fmt.Sprintf(format, args...),
			Hint:    "Use kits whose volumes and host mounts are not at or over the folders that the sandbox mounts, or turn the capability off: --reject-capability " + types[p],
		}
	}
	if usesBaseDisk(m.drivers[sb.Backend]) && len(sb.Mounts)+len(paths) > guestproto.MaxBootShares {
		return &Error{
			Code:   CodeInvalid,
			Reason: ReasonKitInvalid,
			Message: fmt.Sprintf("sandbox %s would have %d mounts with the kit storage; the %s backend shares at most %d folders",
				sb.Name, len(sb.Mounts)+len(paths), sb.Backend, guestproto.MaxBootShares),
			Hint: "Use fewer mounts, or kits with fewer volumes and host mounts.",
		}
	}
	for _, p := range paths {
		for _, mt := range sb.Mounts {
			if guestWithin(mt.Destination, p) {
				return refuse(p, "would hide the mount at %s", mt.Destination)
			}
			if mt.Review && guestWithin(p, mt.Destination) {
				return refuse(p, "is in the review workspace %s", mt.Destination)
			}
			if mt.ReadOnly && guestWithin(p, mt.Destination) {
				return refuse(p, "is in the read-only mount %s", mt.Destination)
			}
		}
		if sb.Mode == ModeClone && sb.Workdir != "" && (guestWithin(p, sb.Workdir) || guestWithin(sb.Workdir, p)) {
			return refuse(p, "overlaps the clone at %s", sb.Workdir)
		}
		for _, s := range sb.Shadows {
			if guestWithin(p, s) || guestWithin(s, p) {
				return refuse(p, "overlaps the shadow folder %s", s)
			}
		}
		if docker && (guestWithin(guestDockerDir, p) || guestWithin(p, guestDockerDir)) {
			return refuse(p, "overlaps the Docker folder %s", guestDockerDir)
		}
	}
	return nil
}

// checkVolumeConfigs checks each volume request of reqs of the sandbox name
// sandbox against the kept request at its path: the record of a block
// volume, or a request of the old kits old. The size, the mode and the
// tmpfs setting must be the same. An omitted size or mode is not the same
// as a given one. The caller holds volumeMu.
func (m *manager) checkVolumeConfigs(sandbox string, reqs, old []kits.VolumeRequest, comp *kits.Composition) error {
	for _, r := range reqs {
		name := volumeName(r.Path)
		v, err := m.readVolumeEntry(sandbox, name)
		switch {
		case err == nil:
			kept := kits.VolumeRequest{Path: v.rec.Path, Size: v.rec.Size, SizeBytes: v.rec.SizeBytes, Mode: v.rec.Mode, HasMode: v.rec.HasMode}
			if field := volumeConfigDiff(kept, r); field != "" {
				return volumeConfigError(sandbox, name, r.Path, field, comp)
			}
			continue
		case !errors.Is(err, fs.ErrNotExist):
			return &Error{
				Code:    CodeConflict,
				Message: fmt.Sprintf("the record of volume %s of sandbox %s is not valid: %s", name, sandbox, cleanText(err.Error(), maxErrText)),
				Hint:    "Remove the volume to start again with empty storage: sandpit kit volumes rm " + name + " --sandbox " + sandbox,
			}
		}
		for _, o := range old {
			if o.Path != r.Path {
				continue
			}
			if field := volumeConfigDiff(o, r); field != "" {
				return volumeConfigError(sandbox, name, r.Path, field, comp)
			}
		}
	}
	return nil
}

// volumeConfigDiff returns the first setting ("tmpfs", "size" or "mode")
// that is not the same in the kept request kept and the new request r, or
// empty.
func volumeConfigDiff(kept, r kits.VolumeRequest) string {
	switch {
	case kept.Tmpfs != r.Tmpfs:
		return "tmpfs"
	case (kept.Size != "") != (r.Size != "") || kept.SizeBytes != r.SizeBytes:
		return "size"
	case kept.HasMode != r.HasMode || kept.HasMode && kept.Mode != r.Mode:
		return "mode"
	}
	return ""
}

// volumeConfigError is the error of a request that does not match the kept
// storage at its path.
func volumeConfigError(sandbox, name, p, field string, comp *kits.Composition) *Error {
	return &Error{
		Code:   CodeConflict,
		Reason: ReasonKitInvalid,
		Message: fmt.Sprintf("the kits ask for the volume at %s of sandbox %s with another %s setting than the kept volume; "+
			"Sandpit does not change the %s of a kept volume", kitPathText(p, comp), sandbox, strconv.Quote(field), field),
		Hint: "Use the earlier setting in the kits, or remove the kept volume first: sandpit kit volumes rm " + name + " --sandbox " + sandbox,
	}
}

// oldVolumeRequests returns the volume requests of the kit state st of a
// recreate, or nil. A kit state that the daemon cannot translate gives
// nil: the records of the block volumes still apply.
func oldVolumeRequests(kc *kitCreate, st *kits.KitState) []kits.VolumeRequest {
	if st == nil || !stateTypes(st)[spec.CapabilityVolume] {
		return nil
	}
	comp, err := st.Restore()
	if err != nil {
		return nil
	}
	tr, err := kitTranslation(comp, kc.sb, nil)
	if err != nil {
		return nil
	}
	return tr.Volumes
}

// kitPathText returns the guest path p for an error: with each argument
// value of the kits of comp of 4 bytes or more replaced, and clean.
func kitPathText(p string, comp *kits.Composition) string {
	if comp != nil {
		for _, r := range comp.Refs {
			for _, v := range r.Args {
				if len(v) >= 4 {
					p = strings.ReplaceAll(p, v, "<value>")
				}
			}
		}
	}
	return cleanText(p, 512)
}
