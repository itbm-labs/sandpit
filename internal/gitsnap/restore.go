package gitsnap

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/review"
)

// Reasons of a path that Restore did not change.
const (
	ConflictChanged = "the file changed during the restore"
	ConflictExists  = "a file that no checkpoint has is at this path"
	ConflictFolder  = "a folder of the path is not a folder"
	ConflictLeftOut = "the checkpoint does not have this path"
	ConflictIgnored = "Git ignored this path at the time of the checkpoint"
	ConflictMode    = "its permissions cannot change"
)

// tempPrefix starts the names of the temporary files of Restore.
const tempPrefix = ".sandpit-restore-"

// RestoreOptions are the options of Restore.
type RestoreOptions struct {
	// Progress gets the number of the changed files and of all files to
	// change.
	Progress func(done, total int)
	// NewFolder tells that dir is a new folder, and not the folder of the
	// copy: no file in it is a file that only the user has. Restore then
	// does not write the files that Git ignored, and it deletes each file
	// that the copy could have and does not have.
	NewFolder bool
}

// RestoreResult tells what a Restore did.
type RestoreResult struct {
	// Written and Deleted are the numbers of files.
	Written, Deleted int
	// Changed are the paths of these files.
	Changed []string
	// Kept are the paths that differ from the copy, and that Restore did
	// not change.
	Kept []Skipped
}

// Restore makes the files of the folder dir the files of the copy name. now
// is the result of a Save of dir just before: Restore changes only files
// that are still as that Save read them, so nothing is lost. After an error,
// some files have the new state; the result tells how many.
//
// Restore does not delete a file that the copy left out or that Git ignored
// at the time of the copy, because the copy cannot bring it back. The rules
// for ignored files can be different now. Save with SaveOptions.With gives a
// now that does not have most of these files.
//
// Restore writes each file to a temporary name first, and then renames it.
// For a file or a folder with the content of the copy, it takes away the
// rights that the group and the other users did not have in the copy.
func (s *Store) Restore(ctx context.Context, dir string, now *Snapshot, name string, o RestoreOptions) (RestoreResult, error) {
	var res RestoreResult
	if now == nil || now.keys == nil {
		return res, errors.New("a restore needs a new copy of the folder")
	}
	to, err := s.Load(ctx, name)
	if err != nil {
		return res, err
	}
	changes, _, err := s.changes(ctx, now.Commit, to.Commit, 0, false)
	if err != nil {
		return res, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return res, err
	}
	defer root.Close()
	rs := &restorer{s: s, ctx: ctx, now: now, res: &res, dirs: dirCache{root: root}, modes: to.Modes.index()}
	rs.findLinks(len(changes))
	defer rs.dirs.close()
	defer rs.stop()
	rs.uid, rs.gid, rs.owned = owner(root)
	left := pathSet{}
	for _, sk := range to.Skipped {
		left[sk.path()] = true
	}
	ignored, included := newPathSet(to.Ignored), newPathSet(to.Included)
	// With a list that is not complete, each file that the rules of now do
	// not ignore can be one that the old rules did.
	unknown := to.IgnoredMore && slices.ContainsFunc(changes, func(c Change) bool { return isRules(c.Path) })
	step := func() {
		if o.Progress != nil {
			o.Progress(res.Written+res.Deleted+len(res.Kept), len(changes))
		}
	}
	// The deletes first, from the end, so that a file can take the place of
	// a folder and a folder the place of a file.
	for _, c := range slices.Backward(changes) {
		if c.Status != 'D' {
			continue
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if left.find(c.Path) != "" {
			rs.keep(c.Path, ConflictLeftOut)
			continue
		}
		if !o.NewFolder && !included[c.Path] && (unknown || ignored.find(c.Path) != "") {
			rs.keep(c.Path, ConflictIgnored)
			continue
		}
		if err := rs.remove(c); err != nil {
			return res, err
		}
		step()
	}
	for _, c := range changes {
		if c.Status == 'D' || o.NewFolder && included[c.Path] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if err := rs.write(c); err != nil {
			return res, err
		}
		step()
	}
	return res, rs.tighten(changes)
}

type restorer struct {
	s     *Store
	ctx   context.Context
	now   *Snapshot
	res   *RestoreResult
	dirs  dirCache
	uid   int
	gid   int
	owned bool
	// modes has the permission bits of the copy.
	modes *modeIndex
	// links are the paths of each file that has more than one hard link in
	// the workspace, by the inode. relinked are the states of these paths
	// after the restore removed another link of the file.
	links    map[uint64][]string
	relinked map[string]fileKey

	// cat is "git cat-file --batch".
	cat    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	stderr capBuffer
}

func (rs *restorer) keep(p, reason string) {
	rs.res.Kept = append(rs.res.Kept, Skipped{Path: p, Reason: reason})
}

// hostError makes the error of a file operation. The path of a file comes
// from the guest, so the error does not have it.
func hostError(what string, err error) error {
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		err = pe.Err
	case errors.As(err, &le):
		err = le.Err
	}
	return fmt.Errorf("cannot %s in the workspace: %w", what, err)
}

// same tells if the entry fi at the path p is still what the Save read.
func (rs *restorer) same(p string, fi fs.FileInfo) bool {
	want, ok := rs.now.keys[p]
	if k, again := rs.relinked[p]; again {
		want = k
	}
	got, _ := keyOf(fi)
	return ok && got == want
}

// findLinks finds the files with more than one hard link in the workspace,
// when the restore has n changes.
func (rs *restorer) findLinks(n int) {
	if n < 2 {
		return
	}
	first := make(map[uint64]string, len(rs.now.keys))
	for p, k := range rs.now.keys {
		if k.ino == 0 || !k.mode.IsRegular() {
			continue
		}
		q, ok := first[k.ino]
		if !ok {
			first[k.ino] = p
			continue
		}
		if rs.links == nil {
			rs.links = map[uint64][]string{}
		}
		if len(rs.links[k.ino]) == 0 {
			rs.links[k.ino] = []string{q}
		}
		rs.links[k.ino] = append(rs.links[k.ino], p)
	}
}

// unlinked notes the new state of the other hard links of the file that was
// at the path p: the remove of one link changes the change time of the file.
func (rs *restorer) unlinked(p string) {
	for _, q := range rs.links[rs.now.keys[p].ino] {
		if q == p {
			continue
		}
		r, err := rs.dirs.open(parentOf(q))
		if err != nil {
			continue
		}
		fi, err := r.Lstat(path.Base(q))
		if err != nil {
			continue
		}
		k, _ := keyOf(fi)
		if want := rs.now.keys[q]; k.ino == want.ino && k.mode == want.mode && k.size == want.size && k.mtime == want.mtime {
			if rs.relinked == nil {
				rs.relinked = map[string]fileKey{}
			}
			rs.relinked[q] = k
		}
	}
}

// tighten takes away the rights of the group and the other users that they
// did not have in the copy, for the files and folders that the restore did
// not write.
func (rs *restorer) tighten(changes []Change) error {
	if rs.modes == nil || runtime.GOOS == "windows" {
		return nil
	}
	written := make(map[string]bool, len(changes))
	for _, c := range changes {
		written[c.Path] = true
	}
	was, folders := rs.now.Modes.index(), map[string]bool{}
	for _, p := range slices.Sorted(maps.Keys(rs.now.keys)) {
		if err := rs.ctx.Err(); err != nil {
			return err
		}
		for dir := parentOf(p); dir != "" && !folders[dir]; dir = parentOf(dir) {
			folders[dir] = true
		}
		k := rs.now.keys[p]
		if written[p] || !k.mode.IsRegular() {
			continue
		}
		bits, ok := rs.modes.bits(p, k.mode&0o100 != 0)
		if perm := k.mode.Perm(); ok && perm&0o077&^bits != 0 && !rs.chmodFile(p, perm&(bits|0o700)) {
			rs.keep(p, ConflictMode)
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(folders)) {
		bits, ok := rs.modes.folderBits(dir)
		if cur, known := was.folderBits(dir); !ok || known && cur&0o077&^bits == 0 {
			continue
		}
		if !rs.chmodFolder(dir, bits) {
			rs.keep(dir, ConflictMode)
		}
	}
	return nil
}

// chmodFile gives the file p, which is still as the Save read it, the
// permission bits perm.
func (rs *restorer) chmodFile(p string, perm fs.FileMode) bool {
	r, err := rs.dirs.open(parentOf(p))
	if err != nil {
		return errors.Is(err, errNoDir)
	}
	f, fi, err := openRegular(r, path.Base(p))
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	defer f.Close()
	if !rs.same(p, fi) {
		return true // The user changed it.
	}
	if f.Chmod(perm) != nil {
		return false
	}
	rs.res.Written++
	rs.res.Changed = append(rs.res.Changed, p)
	return true
}

// chmodFolder leaves the group and the other users only the rights of bits on
// the folder dir.
func (rs *restorer) chmodFolder(dir string, bits fs.FileMode) bool {
	r, err := rs.dirs.open(dir)
	if err != nil {
		return errors.Is(err, errNoDir)
	}
	fi, err := r.Stat(".")
	if err != nil {
		return false
	}
	perm := fi.Mode().Perm()
	return perm&0o077&^bits == 0 || r.Chmod(".", perm&(bits|0o700)) == nil
}

// remove deletes a file, and then its folders that are empty.
func (rs *restorer) remove(c Change) error {
	if review.IsGitPath(c.Path) {
		return nil
	}
	r, err := rs.dirs.open(parentOf(c.Path))
	if errors.Is(err, errNoDir) {
		return nil // The user deleted it.
	}
	if err != nil {
		return hostError("open a folder", err)
	}
	name := path.Base(c.Path)
	fi, err := r.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return hostError("read a file", err)
	case !rs.same(c.Path, fi):
		rs.keep(c.Path, ConflictChanged)
		return nil
	}
	if err := r.Remove(name); err != nil {
		return hostError("delete a file", err)
	}
	rs.unlinked(c.Path)
	rs.res.Deleted++
	rs.res.Changed = append(rs.res.Changed, c.Path)
	for dir := parentOf(c.Path); dir != ""; dir = parentOf(dir) {
		rs.dirs.close()
		up, err := rs.dirs.open(parentOf(dir))
		if err != nil {
			break
		}
		// Remove deletes a folder only when it is empty.
		if fi, err := up.Lstat(path.Base(dir)); err != nil || !fi.IsDir() || up.Remove(path.Base(dir)) != nil {
			break
		}
	}
	return nil
}

// write makes a new file or replaces a file.
func (rs *restorer) write(c Change) error {
	if review.IsGitPath(c.Path) {
		return nil
	}
	r, err := rs.makeDirs(parentOf(c.Path))
	if errors.Is(err, errNoDir) {
		rs.keep(c.Path, ConflictFolder)
		return nil
	}
	if err != nil {
		return hostError("make a folder", err)
	}
	name := path.Base(c.Path)
	old, ok, err := rs.target(r, c.Path, name)
	if err != nil || !ok {
		return err
	}
	size, err := rs.blob(c.NewID)
	if err != nil {
		return err
	}
	if c.NewMode == 0o120000 {
		return rs.link(r, c, name, size)
	}
	f, tmp, err := createTemp(r)
	if err != nil {
		return hostError("make a file", err)
	}
	_, err = io.CopyN(f, rs.out, size)
	if err != nil {
		err = fmt.Errorf("cannot copy a file to the workspace: %w", err)
	} else {
		err = rs.endBlob()
	}
	if err == nil {
		if err = f.Chmod(rs.newMode(old, c)); err != nil {
			err = hostError("change the mode of a file", err)
		}
	}
	if err == nil && rs.owned {
		if err = f.Chown(rs.uid, rs.gid); err != nil {
			err = hostError("change the owner of a file", err)
		}
	}
	if cerr := f.Close(); err == nil && cerr != nil {
		err = hostError("write a file", cerr)
	}
	return rs.rename(r, c, name, tmp, err)
}

// target checks the entry that a write replaces. ok is false when it must
// stay.
func (rs *restorer) target(r *os.Root, p, name string) (old fs.FileInfo, ok bool, err error) {
	fi, err := r.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, hostError("read a file", err)
	}
	if rs.same(p, fi) {
		return fi, true, nil
	}
	reason := ConflictExists
	if _, known := rs.now.keys[p]; known {
		reason = ConflictChanged
	}
	rs.keep(p, reason)
	return nil, false, nil
}

// rename puts the temporary file in its place, or removes it after an error.
func (rs *restorer) rename(r *os.Root, c Change, name, tmp string, err error) error {
	if err != nil {
		_ = r.Remove(tmp)
		return err
	}
	// The copy of the data can take a long time. Check the target again.
	_, ok, err := rs.target(r, c.Path, name)
	if err == nil && ok {
		if err = r.Rename(tmp, name); err == nil {
			rs.unlinked(c.Path)
			rs.res.Written++
			rs.res.Changed = append(rs.res.Changed, c.Path)
			return nil
		}
		err = hostError("rename a file", err)
	}
	_ = r.Remove(tmp)
	return err
}

func (rs *restorer) link(r *os.Root, c Change, name string, size int64) error {
	if size > maxPath {
		return errors.New("the store has a symbolic link that is too long")
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(rs.out, b); err != nil {
		return fmt.Errorf("cannot read a file of the store: %w", err)
	}
	if err := rs.endBlob(); err != nil {
		return err
	}
	tmp := tempName()
	if err := r.Symlink(filepath.FromSlash(string(b)), tmp); err != nil {
		return hostError("make a symbolic link", err)
	}
	var err error
	if rs.owned {
		if err = r.Lchown(tmp, rs.uid, rs.gid); err != nil {
			err = hostError("change the owner of a file", err)
		}
	}
	return rs.rename(r, c, name, tmp, err)
}

// makeDirs opens the folder dir, and makes the folders that do not exist.
func (rs *restorer) makeDirs(dir string) (*os.Root, error) {
	r, err := rs.dirs.open(dir)
	if !errors.Is(err, errNoDir) {
		return r, err
	}
	for i := 0; i <= len(dir); i++ {
		if i < len(dir) && dir[i] != '/' {
			continue
		}
		p := dir[:i]
		up, err := rs.dirs.open(parentOf(p))
		if err != nil {
			return nil, err
		}
		switch err := up.Mkdir(path.Base(p), 0o700); {
		case errors.Is(err, fs.ErrExist):
		case err != nil:
			return nil, err
		default:
			// Not the umask of the daemon: the folder can be private.
			if err := up.Chmod(path.Base(p), rs.modes.folder(p)); err != nil && runtime.GOOS != "windows" {
				return nil, err
			}
			if rs.owned {
				if err := up.Lchown(path.Base(p), rs.uid, rs.gid); err != nil {
					return nil, err
				}
			}
		}
	}
	return rs.dirs.open(dir)
}

// newMode returns the mode of a restored file: the bits of the copy. The
// group and the other users get no right that they do not have for the file
// old, which the restored file replaces.
func (rs *restorer) newMode(old fs.FileInfo, c Change) fs.FileMode {
	exec := c.NewMode == 0o100755
	m := rs.modes.file(c.Path, exec) | 0o400
	if old != nil && old.Mode().IsRegular() && runtime.GOOS != "windows" {
		now := old.Mode().Perm()&0o066 | 0o600
		if rs.modes == nil {
			m = now
		}
		m &= now
	}
	if exec {
		m |= (m & 0o444) >> 2
	}
	return m
}

func createTemp(r *os.Root) (*os.File, string, error) {
	name := tempName()
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	return f, name, err
}

func tempName() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return tempPrefix + hex.EncodeToString(b[:])
}

// blob asks "git cat-file" for an object, and returns its size. The data
// comes next on rs.out.
func (rs *restorer) blob(id string) (int64, error) {
	if rs.cat == nil {
		cmd := rs.s.command(rs.ctx, "cat-file", "--batch")
		rs.stderr.limit = 4 << 10
		cmd.Stderr = &rs.stderr
		in, err := cmd.StdinPipe()
		if err != nil {
			return 0, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return 0, err
		}
		if err := cmd.Start(); err != nil {
			return 0, err
		}
		rs.cat, rs.in, rs.out = cmd, in, bufio.NewReaderSize(out, 256<<10)
	}
	if _, err := io.WriteString(rs.in, id+"\n"); err != nil {
		return 0, gitError(rs.ctx, "cat-file", err, "")
	}
	line, err := rs.out.ReadString('\n')
	if err != nil {
		return 0, gitError(rs.ctx, "cat-file", err, "")
	}
	f := strings.Fields(line)
	if len(f) != 3 || f[0] != id || f[1] != "blob" {
		return 0, errors.New("the store does not have a file of the copy")
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil || size < 0 {
		return 0, errors.New("git cat-file gave a bad size")
	}
	return size, nil
}

// endBlob reads the line feed after the data of an object.
func (rs *restorer) endBlob() error {
	if b, err := rs.out.ReadByte(); err != nil || b != '\n' {
		return errors.New("git cat-file gave bad data")
	}
	return nil
}

func (rs *restorer) stop() {
	if rs.cat != nil {
		rs.in.Close()
		_, _ = io.Copy(io.Discard, rs.out)
		_ = rs.cat.Wait()
	}
}
