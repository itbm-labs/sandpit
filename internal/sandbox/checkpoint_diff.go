package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/gitsnap"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
)

// The comparison of two states of a sandbox: two checkpoints, or a
// checkpoint and the state of now.
//
// The driver gives each layer of a disk as a tar stream
// (backend.Snapshotter.ExportSnapshot), with only what the sandbox wrote on
// top of the template or of the workspace. The manager keeps the type, the
// mode, the owner, the size and the digest of each entry, and compares the
// two lists. The streams come from the sandbox and are untrusted: the sizes
// have limits, no file of them goes to the host, and each path is cleaned
// before a client gets it.

const (
	// maxDiffChanges is the number of changes that each part of a
	// CheckpointDiff lists.
	maxDiffChanges = 2000
	// maxDiffPatch limits the patch of the workspace.
	maxDiffPatch = 4 << 20
	// maxManifestEntries is the number of files in one layer that the
	// manager compares.
	maxManifestEntries = 500_000

	whiteoutPrefix = ".wh."
	whiteoutOpaque = ".wh..wh..opq"
)

// CheckpointDiffRequest is the request of DiffCheckpoint.
type CheckpointDiffRequest struct {
	// Sandbox is the name or the ID of the sandbox.
	Sandbox string
	// From is the ID or the name of a checkpoint, or CheckpointLatest.
	From string
	// To is another checkpoint of the sandbox. Empty or CheckpointCurrent
	// means the state of now.
	To string
	// Parts are the parts to compare. Empty means the parts that both
	// states have.
	Parts []CheckpointPart
	// Patch also gives the changes of the text files of the workspace.
	Patch bool
}

// ChangeStatus tells what happened to a path between two states.
type ChangeStatus string

// Values of ChangeStatus.
const (
	ChangeAdded    ChangeStatus = "added"
	ChangeModified ChangeStatus = "modified"
	ChangeDeleted  ChangeStatus = "deleted"
)

// CheckpointChange is one changed path of a CheckpointDiff.
type CheckpointChange struct {
	// Path is a guest path for the disk, and a path relative to the
	// workspace for the other parts. It is only for people: characters that
	// a terminal does not show are replaced.
	Path   string
	Status ChangeStatus
	// Folder tells that the path is a folder.
	Folder bool
	// OldSize and NewSize are the sizes of a file in bytes, or -1.
	OldSize, NewSize int64
	// Added and Deleted are the numbers of lines of a text file of the
	// workspace.
	Added, Deleted int
	// Binary tells that a file of the workspace is not text.
	Binary bool
	// Mode are the permission bits of the two states. It is nil when they
	// are the same, or when the comparison does not know them.
	Mode *ModeChange
}

// ModeChange is a change of the permission bits of a path.
type ModeChange struct{ Old, New uint32 }

// modeChange returns the change from the permission bits a to b, or nil.
func modeChange(a, b int64) *ModeChange {
	const bits = 0o7777
	if a < 0 || b < 0 || a&bits == b&bits {
		return nil
	}
	return &ModeChange{Old: uint32(a & bits), New: uint32(b & bits)}
}

// CheckpointChanges are the changes of one part.
type CheckpointChanges struct {
	// Changes are the changes in the order of the paths, at most 2000.
	Changes []CheckpointChange
	// More tells that Changes does not have all changes.
	More bool
}

// CheckpointDiff is the difference between two states of a sandbox. A part
// that the states do not have is nil, and Notes tells why.
type CheckpointDiff struct {
	// From and To are the IDs of the checkpoints. To is CheckpointCurrent
	// for the state of now.
	From, To string
	// Disk are the changes of the root file system of the sandbox.
	Disk *CheckpointChanges
	// Review are the changes of the sandbox in review mode that wait on its
	// disk.
	Review *CheckpointChanges
	// Workspace are the changes of the host workspace.
	Workspace *CheckpointChanges
	// Patch is the patch of the workspace in the format of git diff. It is
	// untrusted text. PatchMore tells that the patch is not complete.
	Patch     string
	PatchMore bool
	// Notes tell what the comparison does not have.
	Notes []string
}

// DiffCheckpoint compares a checkpoint of a sandbox with another one or with
// the state of now. It does not compare the Docker data and the shadow
// folders. For the state of now of a running sandbox, it copies the layers of
// the disk first, and the sandbox cannot write for the last step.
//
// It holds the checkpoint lock of the sandbox, so that a removal of a
// checkpoint and another comparison wait. It ends with ctx, and when the
// sandbox is removed.
func (m *Manager) DiffCheckpoint(ctx context.Context, req CheckpointDiffRequest) (*CheckpointDiff, error) {
	return m.impl.diffCheckpoint(ctx, req)
}

// diffSide is one of the two states of a comparison.
type diffSide struct {
	file *checkpointFile // nil: the state of now
	// dir is the snapshot folder of the disk, or "" for the disk of a
	// stopped sandbox.
	dir string
	// name is the name of the copy of the workspace in the repository.
	name string
}

func (s *diffSide) id() string {
	if s.file == nil {
		return CheckpointCurrent
	}
	return s.file.Checkpoint.ID
}

func (s *diffSide) label() string {
	if s.file == nil {
		return "The state of now"
	}
	return "Checkpoint " + checkpointLabel(s.file.Checkpoint)
}

func (m *manager) diffCheckpoint(ctx context.Context, req CheckpointDiffRequest) (_ *CheckpointDiff, err error) {
	e, xerr := m.lookup(req.Sandbox)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	wantDisk, wantWorkspace, explicit, xerr := checkpointParts(sb, req.Parts)
	if xerr != nil {
		return nil, xerr
	}
	from, to := &diffSide{}, &diffSide{}
	find := func() *Error {
		var xerr *Error
		if from.file, xerr = m.findCheckpoint(e, req.From); xerr != nil {
			return xerr
		}
		if req.To != "" && req.To != CheckpointCurrent {
			to.file, xerr = m.findCheckpoint(e, req.To)
		}
		return xerr
	}
	if xerr := find(); xerr != nil {
		return nil, xerr
	}
	// nctx is the context of the work that reads the state of now. The
	// caller of unlock does not need that state any more.
	unlock, nctx := func() {}, ctx
	if to.file == nil {
		// No start, stop or apply changes the disk.
		if err := lockEntry(ctx, e); err != nil {
			return nil, asError(err, CodeUnavailable)
		}
		unlock = sync.OnceFunc(func() { unlockEntry(e) })
		defer func() { unlock() }()
		if xerr := m.checkGone(e); xerr != nil {
			return nil, xerr
		}
		sb, _ = m.snapshot(e)
		if xerr := checkCheckpointState(sb); xerr != nil {
			return nil, xerr
		}
		if xerr := m.checkRestoring(sb); xerr != nil {
			return nil, xerr
		}
	}
	opctx := ctx
	ctx, release, err := m.sharedCheckpoints(ctx, e)
	if err != nil {
		return nil, err
	}
	defer release()
	defer func() {
		removed := errors.Is(context.Cause(ctx), errPullRemoved) || errors.Is(context.Cause(nctx), errPullRemoved)
		if err != nil && removed && opctx.Err() == nil {
			err = newError(CodeConflict, "", "the comparison stopped, because sandbox %s is being removed", sb.Name)
		}
	}()
	if to.file == nil {
		c, done, ok := m.stopOnRemove(ctx, e)
		if !ok {
			return nil, newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
		}
		nctx = c
		unlock = sync.OnceFunc(func() {
			done()
			unlockEntry(e)
		})
	}
	// The checkpoints can go while the comparison waits for the lock.
	if xerr := find(); xerr != nil {
		return nil, xerr
	}
	d := &CheckpointDiff{From: from.id(), To: to.id()}
	temp := filepath.Join(m.paths.SandboxCheckpointsDir(sb.ID), checkpointNewPref+"diff-"+randHex(4))
	for _, s := range []*diffSide{from, to} {
		if s.file != nil {
			s.dir = filepath.Join(m.paths.SandboxCheckpointsDir(sb.ID), s.file.Checkpoint.ID, checkpointDiskDir)
			s.name = s.file.Checkpoint.ID
		}
	}
	disk := wantDisk && d.hasPart(CheckpointDisk, from, to)
	ws := wantWorkspace && d.hasPart(CheckpointWorkspace, from, to)
	if !disk && !ws {
		return nil, errInvalid("See the parts with: sandpit checkpoint ls "+sb.Name, "the two states have no part to compare")
	}
	var snap backend.Snapshotter
	if disk {
		if snap, xerr = m.snapshotter(sb); xerr != nil {
			return nil, xerr
		}
		if xerr := m.checkDiffDisks(sb, from, to); xerr != nil {
			if explicit || !ws {
				return nil, xerr
			}
			d.Notes = append(d.Notes, "The comparison has no disk: "+xerr.Message+".")
			disk = false
		}
	}
	if ws {
		if err := m.diffWorkspace(nctx, e, sb, from, to, req.Patch, d); err != nil {
			if explicit || !disk || nctx.Err() != nil {
				return nil, err
			}
			d.Notes = append(d.Notes, "The comparison has no workspace: "+asError(err, CodeInternal).Message+".")
		}
	}
	if !disk {
		return d, nil
	}
	if to.file == nil && m.saveRunning(nctx, e, sb) {
		defer m.removeCheckpointDir(context.WithoutCancel(m.ctx), sb.Backend, temp)
		if err := os.Mkdir(temp, 0o700); err != nil {
			return nil, newError(CodeInternal, "", "cannot make the folder of the comparison: %s", cleanText(err.Error(), maxErrText))
		}
		if xerr := m.checkpointSpace(sb, temp, func() int64 { return m.diskEstimate(nctx, e, sb) }); xerr != nil {
			return nil, xerr
		}
		to.dir = filepath.Join(temp, checkpointDiskDir)
		if _, err := m.copyDisk(nctx, e, sb, snap, to.dir, true, func(string) {}); err != nil {
			return nil, err
		}
		unlock()
		nctx = ctx
	}
	if err := m.diffDisk(ctx, nctx, sb, snap, from, to, unlock, d); err != nil {
		return nil, err
	}
	return d, nil
}

// hasPart tells if both states have the part p. It adds a note when only one
// has it.
func (d *CheckpointDiff) hasPart(p CheckpointPart, sides ...*diffSide) bool {
	var missing []*diffSide
	for _, s := range sides {
		if s.file == nil {
			continue
		}
		if p == CheckpointDisk && s.file.Checkpoint.Disk == nil || p == CheckpointWorkspace && s.file.Checkpoint.Workspace == nil {
			missing = append(missing, s)
		}
	}
	if len(missing) == 0 {
		return true
	}
	for _, s := range missing {
		d.Notes = append(d.Notes, s.label()+" does not have the "+string(p)+".")
	}
	return false
}

// checkDiffDisks refuses disks of different templates.
func (m *manager) checkDiffDisks(sb *Sandbox, from, to *diffSide) *Error {
	if to.file == nil {
		return checkDiskFits(sb, from.file)
	}
	if a, b := from.file, to.file; a.Backend != b.Backend || a.TemplateDigest != b.TemplateDigest {
		return newError(CodeConflict, "Compare only the workspace: add --only workspace.", "the two checkpoints have disks of different templates")
	}
	return nil
}

// diffWorkspace compares the copies of the workspace. The caller holds the
// checkpoint lock.
func (m *manager) diffWorkspace(ctx context.Context, e *entry, sb *Sandbox, from, to *diffSide, patch bool, d *CheckpointDiff) error {
	src := sb.Mounts[0].Source
	store, err := m.workspaceStore(ctx, sb)
	if err != nil {
		return workspaceCopyError(ctx, src, err)
	}
	if to.file == nil {
		to.name = "diff-" + randHex(4)
		defer func() {
			if err := store.Delete(context.WithoutCancel(m.ctx), to.name); err != nil {
				m.log.Warn("cannot remove the workspace copy of a comparison", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
			}
			m.goBackground(func() { m.cleanWorkspaceStore(e, sb, false) })
		}()
		_, now, err := m.saveWorkspace(ctx, sb, to.name, workspaceOptions{with: from.name, progress: func(string) {}})
		if err != nil {
			return err
		}
		if len(now.Skipped) > 0 {
			d.Notes = append(d.Notes, "The comparison does not have "+countPaths(len(now.Skipped))+" of the workspace: "+pathList(now.Skipped)+".")
		}
	}
	list, more, err := store.Changes(ctx, from.name, to.name, maxDiffChanges)
	if err != nil {
		return workspaceCopyError(ctx, src, err)
	}
	out := &CheckpointChanges{More: more, Changes: make([]CheckpointChange, 0, len(list))}
	for _, c := range list {
		ch := CheckpointChange{Path: cleanText(c.Path, savelayer.MaxPath), Status: ChangeModified, OldSize: -1, NewSize: -1,
			Added: c.Added, Deleted: c.Deleted, Binary: c.Binary}
		switch c.Status {
		case 'A':
			ch.Status = ChangeAdded
		case 'D':
			ch.Status = ChangeDeleted
		}
		// In Git, only a file has permission bits, and not a link.
		if c.OldMode>>12 == 0o10 && c.NewMode>>12 == 0o10 {
			ch.Mode = modeChange(int64(c.OldMode), int64(c.NewMode))
		}
		out.Changes = append(out.Changes, ch)
	}
	d.Workspace = out
	if !patch || len(list) == 0 {
		return nil
	}
	var buf bytes.Buffer
	err = store.Patch(ctx, from.name, to.name, &buf, maxDiffPatch)
	if errors.Is(err, gitsnap.ErrPatchLimit) {
		d.PatchMore, err = true, nil
	}
	if err != nil {
		return workspaceCopyError(ctx, src, err)
	}
	d.Patch = strings.ToValidUTF8(buf.String(), "\uFFFD")
	return nil
}

// diffDisk compares the layers of the two disks. nctx is the context for the
// state of now, and release runs when the comparison does not need that state
// any more.
func (m *manager) diffDisk(ctx, nctx context.Context, sb *Sandbox, snap backend.Snapshotter, from, to *diffSide, release func(), d *CheckpointDiff) error {
	parts := []backend.SnapshotPart{backend.SnapshotRoot}
	if sb.Mode == ModeReview {
		parts = append(parts, backend.SnapshotReview)
	}
	read := func(ctx context.Context, s *diffSide, part backend.SnapshotPart) (diskManifest, error) {
		o := backend.ExportOptions{MaxBytes: savelayer.DefaultMaxBytes, MaxEntries: maxManifestEntries}
		if part == backend.SnapshotRoot {
			o.Exclude = diffExcludes(sb)
		}
		return readSnapshotManifest(ctx, snap, sb.ID, s.dir, part, o)
	}
	fail := func(err error) error {
		if ctx.Err() != nil {
			return asError(ctx.Err(), CodeUnavailable)
		}
		if errors.Is(err, errManifestLimit) {
			return newError(CodeInvalid, "Compare only the workspace: add --only workspace.", "the disk of sandbox %s has too many changed files to compare", sb.Name)
		}
		return newError(CodeInternal, "", "cannot read the disk of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	// The state of now first, so that the sandbox can start again soon.
	newer := map[backend.SnapshotPart]diskManifest{}
	for _, p := range parts {
		man, err := read(nctx, to, p)
		if err != nil && !errors.Is(err, backend.ErrNoSnapshotPart) {
			return fail(err)
		}
		if err == nil {
			newer[p] = man
		}
	}
	release()
	for _, p := range parts {
		older, err := read(ctx, from, p)
		if err != nil && !errors.Is(err, backend.ErrNoSnapshotPart) {
			return fail(err)
		}
		now, ok := newer[p]
		if err != nil && !ok {
			if p == backend.SnapshotReview {
				d.Notes = append(d.Notes, "The comparison does not have the changes that wait in the sandbox, because the "+sb.Backend+" backend cannot read them. See them with: sandpit diff "+sb.Name)
			}
			continue
		}
		base, prefix := (func(string) (bool, bool))(nil), ""
		if p == backend.SnapshotRoot {
			root := m.templateRoot(sb)
			if root != nil {
				defer root.Close()
				base = rootHas(root)
			}
			prefix = "/"
		}
		out := compareManifests(older, now, base, prefix)
		if p == backend.SnapshotRoot {
			d.Disk = out
		} else {
			d.Review = out
		}
	}
	return nil
}

// diffExcludes returns the guest paths that a comparison of a disk leaves
// out: what a move leaves out, and the Git files of the clone in clone mode.
func diffExcludes(sb *Sandbox) []string {
	out := moveExcludes(sb)
	if sb.Clone != nil && path.IsAbs(sb.Clone.Path) {
		out = append(out, path.Join(sb.Clone.Path, ".git"))
		slices.Sort(out)
	}
	return out
}

// templateRoot opens the unpacked root file system of the template of a
// sandbox. It returns nil when the store has none.
func (m *manager) templateRoot(sb *Sandbox) *os.Root {
	if m.tpl == nil {
		return nil
	}
	t, err := m.tpl.Get(sb.Template.Digest)
	if err != nil || t.RootfsDir == "" {
		return nil
	}
	root, err := os.OpenRoot(t.RootfsDir)
	if err != nil {
		return nil
	}
	return root
}

// rootHas returns a function that tells if root has a path. known is false
// when it cannot tell.
func rootHas(root *os.Root) func(string) (has, known bool) {
	return func(p string) (bool, bool) {
		_, err := root.Lstat(filepath.FromSlash(p))
		if err == nil {
			return true, true
		}
		return false, errors.Is(err, fs.ErrNotExist)
	}
}

// errManifestLimit is the error of a layer with too many entries.
var errManifestLimit = errors.New("the layer has too many entries")

// diskEntry is one entry of a layer.
type diskEntry struct {
	// kind is a type flag of archive/tar, or whiteout for a path that the
	// layer removes.
	kind byte
	// opaque tells that a folder hides the folder of the layer below.
	opaque   bool
	mode     int64
	uid, gid int
	size     int64
	sum      [sha256.Size]byte
	link     string
	dev      [2]int64
}

const whiteout = 'w'

// diskManifest are the entries of a layer. The keys are clean relative
// paths, and "" is the root folder.
type diskManifest map[string]*diskEntry

// readSnapshotManifest reads one layer of a snapshot from the driver.
func readSnapshotManifest(ctx context.Context, snap backend.Snapshotter, id, dir string, part backend.SnapshotPart, o backend.ExportOptions) (diskManifest, error) {
	pr, pw := io.Pipe()
	exported := make(chan error, 1)
	go func() {
		_, err := snap.ExportSnapshot(ctx, id, dir, part, o, pw)
		_ = pw.CloseWithError(err)
		exported <- err
	}()
	man, err := readManifest(pr, maxManifestEntries)
	if err != nil {
		// The export stops at its next write.
		_ = pr.CloseWithError(err)
	} else {
		_, _ = io.Copy(io.Discard, pr)
	}
	eerr := <-exported
	switch {
	case errors.Is(eerr, backend.ErrNoSnapshotPart):
		return nil, eerr
	case errors.Is(err, errManifestLimit):
		return nil, err
	case eerr != nil:
		return nil, eerr
	}
	return man, err
}

// readManifest reads a layer from a tar stream. The stream is untrusted.
func readManifest(r io.Reader, limit int) (diskManifest, error) {
	man := diskManifest{}
	tr := tar.NewReader(r)
	for n := 0; ; n++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return man.resolve(), nil
		}
		if err != nil {
			return nil, err
		}
		if n >= limit {
			return nil, errManifestLimit
		}
		name, ok := manifestPath(h.Name)
		if !ok {
			return nil, errors.New("the layer has a path that is not valid")
		}
		dir, base := path.Split(name)
		if base == whiteoutOpaque {
			d := man.folder(strings.TrimSuffix(dir, "/"))
			d.opaque = true
			continue
		}
		if w, ok := strings.CutPrefix(base, whiteoutPrefix); ok {
			if w != "" && w != "." && w != ".." {
				man[dir+w] = &diskEntry{kind: whiteout}
			}
			continue
		}
		e := &diskEntry{kind: h.Typeflag, mode: h.Mode & 0o7777, uid: h.Uid, gid: h.Gid}
		switch h.Typeflag {
		case tar.TypeReg:
			if sparse(h) {
				return nil, errors.New("the layer has a sparse file")
			}
			e.size = h.Size
			sum := sha256.New()
			if _, err := io.Copy(sum, tr); err != nil {
				return nil, err
			}
			sum.Sum(e.sum[:0])
		case tar.TypeDir:
			if old := man[name]; old != nil && old.kind == tar.TypeDir {
				e.opaque = old.opaque
			}
		case tar.TypeLink:
			target, ok := manifestPath(h.Linkname)
			if !ok {
				return nil, errors.New("the layer has a hard link that is not valid")
			}
			e.link = target
		case tar.TypeSymlink:
			if len(h.Linkname) > savelayer.MaxPath {
				return nil, errors.New("the layer has a link that is too long")
			}
			e.link = h.Linkname
		case tar.TypeChar, tar.TypeBlock:
			e.dev = [2]int64{h.Devmajor, h.Devminor}
		case tar.TypeFifo:
		default:
			continue
		}
		man[name] = e
	}
}

// sparse tells if h is a sparse file in the PAX format. No driver writes
// one, and a small stream could give a file of many exabytes to read.
func sparse(h *tar.Header) bool {
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// folder returns the entry of a folder. It adds the folder when the stream
// has a marker for it and not the folder itself.
func (man diskManifest) folder(name string) *diskEntry {
	d := man[name]
	if d == nil || d.kind != tar.TypeDir {
		d = &diskEntry{kind: tar.TypeDir, mode: -1}
		man[name] = d
	}
	return d
}

// resolve gives each hard link the content of its target.
func (man diskManifest) resolve() diskManifest {
	for name, e := range man {
		if e.kind != tar.TypeLink {
			continue
		}
		if t := man[e.link]; t != nil && t.kind == tar.TypeReg {
			c := *t
			man[name] = &c
		}
	}
	return man
}

// manifestPath returns the clean relative form of a path of a tar stream.
func manifestPath(p string) (string, bool) {
	if len(p) > savelayer.MaxPath+1 || strings.IndexByte(p, 0) >= 0 {
		return "", false
	}
	p = strings.TrimPrefix(p, "./")
	c := path.Clean("/" + p)
	if strings.Trim(p, "/") != strings.TrimPrefix(c, "/") && p != "." {
		return "", false // for example "a/../b"
	}
	return c[1:], true
}

// The states of a path in a layer.
const (
	pathBelow   = iota // the layer below has it, or nobody
	pathPresent        // the layer has it
	pathAbsent         // the layer removed it
)

// state returns the state of the path p. The entry is not nil for
// pathPresent.
func (man diskManifest) state(p string) (int, *diskEntry) {
	if e := man[p]; e != nil {
		if e.kind == whiteout {
			return pathAbsent, nil
		}
		return pathPresent, e
	}
	for p != "" {
		p = strings.TrimSuffix(path.Dir(p), ".")
		if e := man[p]; e != nil && (e.kind != tar.TypeDir || e.opaque) {
			return pathAbsent, nil
		}
	}
	return pathBelow, nil
}

// same tells if two entries have the same content and the same rights. The
// times do not count.
func (e *diskEntry) same(o *diskEntry) bool {
	if e.kind != o.kind || e.uid != o.uid || e.gid != o.gid || e.mode != o.mode && e.mode >= 0 && o.mode >= 0 {
		return false
	}
	return e.size == o.size && e.sum == o.sum && e.link == o.link && e.dev == o.dev
}

func (e *diskEntry) bytes() int64 {
	if e == nil || e.kind != tar.TypeReg {
		return -1
	}
	return e.size
}

// compareManifests compares two layers that are on top of the same files.
// below tells if the files below have a path, and if it knows that; it can be
// nil. A path that only one layer has is a new file or a change of a file
// below: when below does not know, the comparison takes it for a new file.
// prefix goes before each path.
//
// A layer also has the folders of its files. So a folder counts only when it
// is gone, when its rights changed, or when it replaced a folder below.
func compareManifests(a, b diskManifest, below func(string) (has, known bool), prefix string) *CheckpointChanges {
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	// "/" sorts before the other characters, so that a folder comes just
	// before its files.
	sort.Slice(keys, func(i, j int) bool { return pathLess(keys[i], keys[j]) })
	if below == nil {
		below = func(string) (bool, bool) { return false, false }
	}
	out := &CheckpointChanges{Changes: []CheckpointChange{}}
	add := func(p string, st ChangeStatus, folder bool, olds, news int64, mode *ModeChange) {
		if len(out.Changes) >= maxDiffChanges {
			out.More = true
			return
		}
		out.Changes = append(out.Changes, CheckpointChange{Path: prefix + cleanText(p, savelayer.MaxPath), Status: st, Folder: folder, OldSize: olds, NewSize: news, Mode: mode})
	}
	gone := "" // the last deleted folder, with "/"
	for _, p := range keys {
		if p == "" || gone != "" && strings.HasPrefix(p, gone) {
			continue
		}
		sa, ea := a.state(p)
		sb, eb := b.state(p)
		switch {
		case sa == pathPresent && sb == pathPresent:
			da, db := ea.kind == tar.TypeDir, eb.kind == tar.TypeDir
			if !ea.same(eb) || da && db && eb.opaque && !ea.opaque {
				var mode *ModeChange
				if ea.kind == eb.kind {
					mode = modeChange(ea.mode, eb.mode)
				}
				add(p, ChangeModified, db, ea.bytes(), eb.bytes(), mode)
			}
		case sa == pathPresent && ea.kind == tar.TypeDir:
			has, known := below(p)
			if sb == pathAbsent || known && !has {
				add(p, ChangeDeleted, true, -1, -1, nil)
				gone = p + "/"
			}
		case sa == pathPresent:
			if has, _ := below(p); sb == pathBelow && has {
				add(p, ChangeModified, false, ea.bytes(), -1, nil)
			} else {
				add(p, ChangeDeleted, false, ea.bytes(), -1, nil)
			}
		case sb == pathPresent && eb.kind == tar.TypeDir:
			if has, _ := below(p); sa == pathBelow && eb.opaque && has {
				add(p, ChangeModified, true, -1, -1, nil)
			}
		case sb == pathPresent:
			if has, _ := below(p); sa == pathBelow && has {
				add(p, ChangeModified, false, -1, eb.bytes(), nil)
			} else {
				add(p, ChangeAdded, false, -1, eb.bytes(), nil)
			}
		case sa == pathAbsent && sb == pathBelow:
			if has, known := below(p); has || !known {
				add(p, ChangeAdded, false, -1, -1, nil)
			}
		case sa == pathBelow && sb == pathAbsent:
			if has, known := below(p); has || !known {
				add(p, ChangeDeleted, false, -1, -1, nil)
			}
		}
	}
	return out
}

// pathLess sorts paths so that the files of a folder come just after it.
func pathLess(a, b string) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] == b[i] {
			continue
		}
		if a[i] == '/' {
			return true
		}
		if b[i] == '/' {
			return false
		}
		return a[i] < b[i]
	}
	return len(a) < len(b)
}
