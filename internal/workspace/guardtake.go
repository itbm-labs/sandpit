package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The guard never deletes a hook or a config value with no copy: the user can
// have added it, for example with "pre-commit install". The guard first
// renames the hook to a name that Git does not use. Then it gives the content
// to GuardConfig.Keep, and removes the renamed file only when Keep has the
// copy.

// errTooLarge tells that a file is too large for GuardConfig.Keep.
var errTooLarge = errors.New("the file is too large for a copy")

// asideName returns a new name in a Git directory for the entry name. Git
// does not use it.
func asideName(name string) string {
	return fmt.Sprintf("%s%s-%d", quarantinePrefix, name, time.Now().UnixNano())
}

// TakeHook takes the entry rel ("hooks/pre-push") out of the hooks folder of
// the Git directory gitDir, which is open as root. It gives a file or a
// symbolic link to keep. When keep is nil or fails, the entry stays in the Git
// directory under another name (TakenFile.InGitDir).
//
// It removes a folder only when the folder is empty, and a device, a FIFO or
// a socket with no copy, because it has no content. The result is then nil.
func TakeHook(root *os.Root, gitDir, rel string, keep func(*TakenFile) error) (*TakenFile, error) {
	fi, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() && fi.Mode()&fs.ModeSymlink == 0 {
		return nil, root.Remove(rel)
	}
	aside := asideName(path.Base(rel))
	if err := root.Rename(rel, aside); err != nil {
		return nil, err
	}
	t := &TakenFile{GitDir: gitDir, File: rel, UID: -1}
	if fi, err := root.Lstat(aside); err == nil {
		t.Mode = fi.Mode() & (fs.ModePerm | fs.ModeSymlink)
		t.Size = fi.Size()
		if uid, _, ok := fileOwner(fi); ok {
			t.UID = uid
		}
	}
	if err := t.readFrom(root, aside); err == nil && keep != nil {
		if err := keep(t); err == nil {
			t.Content = nil
			if err := root.Remove(aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return t, err
			}
			return t, nil
		}
	}
	t.Content = nil
	t.Copy, t.InGitDir = filepath.Join(gitDir, aside), true
	return t, nil
}

// readFrom reads the content of the file or the target of the link rel.
func (t *TakenFile) readFrom(root *os.Root, rel string) error {
	if t.Mode&fs.ModeSymlink != 0 {
		target, err := root.Readlink(rel)
		if err != nil {
			return err
		}
		t.Target, t.SHA256 = target, hashText([]byte(target))
		return nil
	}
	if t.Size > maxTakenFile {
		return errTooLarge
	}
	b, sum, err := readHook(root, rel, maxTakenFile)
	if err != nil {
		return err
	}
	if b == nil {
		b = []byte{}
	}
	t.Content, t.Size, t.SHA256 = b, int64(len(b)), hex.EncodeToString(sum[:])
	return nil
}

func hashText(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// CopyText is the sentence of an alert that tells where the copy of t is.
func (t *TakenFile) CopyText() string {
	switch {
	case t == nil:
		return ""
	case t.InGitDir:
		return " The file is now " + t.Copy + ", where Git does not use it."
	case t.Mode&fs.ModeSymlink != 0:
		return fmt.Sprintf(" It was a symbolic link to %q.", t.Target)
	case t.Copy == "":
		return ""
	}
	return " A copy is in " + t.Copy + "."
}

// ChangedCopyText is CopyText for a hook that changed, and that has its
// earlier content again.
func (t *TakenFile) ChangedCopyText() string {
	switch {
	case t == nil:
		return ""
	case t.Mode&fs.ModeSymlink != 0 && !t.InGitDir:
		return fmt.Sprintf(" The changed hook was a symbolic link to %q.", t.Target)
	case t.Copy == "":
		return ""
	}
	return " The changed hook is in " + t.Copy + "."
}

// takeHook takes an entry out of the hooks folder (TakeHook). A folder that
// got a new file after the scan gives an error, and the guard then scans
// again.
func (d *dirGuard) takeHook(rel string) (*TakenFile, error) {
	t, err := TakeHook(d.root, d.path, rel, d.keep)
	if errors.Is(err, fs.ErrNotExist) {
		// Its writer, or the guard of another sandbox, removed it.
		return nil, nil
	}
	return t, err
}

// lockConfig makes the lock file of a config file, as Git does, so that no
// Git process writes the config file at the same time. When the lock file
// exists, it returns fs.ErrExist. With force, it uses another name and does
// not wait for Git.
func (d *dirGuard) lockConfig(name string, force bool) (*os.File, string, error) {
	lock := name + ".lock"
	if force {
		lock = asideName(name)
	}
	f, err := d.root.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	return f, lock, err
}

// errNoPlace tells that GuardConfig.Keep is not set.
var errNoPlace = errors.New("there is no place for a copy")

// errConfigLocked tells that Git holds the lock of a config file.
var errConfigLocked = errors.New("another Git process writes the config file")

// revertConfig removes each dangerous variable that is not trusted from a
// config file, and writes the trusted variables of its key again when they are
// gone. It returns what it removed, one item for each key, and the content of
// the new file. When Git holds the lock, it returns errConfigLocked.
//
// changed tells for each item if the key had another value in the snapshot.
func (d *dirGuard) revertConfig(name string, force bool) (taken []TakenFile, changed []bool, data []byte, err error) {
	f, lock, err := d.lockConfig(name, force)
	if errors.Is(err, fs.ErrExist) {
		return nil, nil, nil, errConfigLocked
	}
	if err != nil {
		return nil, nil, nil, err
	}
	done := false
	defer func() {
		f.Close()
		if !done {
			_ = d.root.Remove(lock)
		}
	}()
	// Read again under the lock.
	fi, err := d.root.Lstat(name)
	if err != nil {
		return nil, nil, nil, err
	}
	old, link, ok := readConfig(d.root, name)
	if !ok || link != "" || !fi.Mode().IsRegular() {
		return nil, nil, nil, errors.New("the config file cannot be read")
	}
	if fi.Size() >= maxConfigFile {
		return nil, nil, nil, errTooLarge
	}
	st := d.configs[name]
	bad := map[string][]cfgEntry{}
	var keys []string
	drop := func(e cfgEntry) bool { return isDangerous(e) && !d.accepts(name, e) }
	for _, e := range parseGitConfig(old) {
		if drop(e) {
			if bad[e.key] == nil {
				keys = append(keys, e.key)
			}
			bad[e.key] = append(bad[e.key], e)
		}
	}
	if len(keys) == 0 {
		return nil, nil, old, nil
	}
	var add []cfgEntry
	have := parseGitConfig(old)
	restored := map[string]bool{}
	for _, e := range st.trusted {
		if bad[e.key] != nil && !slices.Contains(have, e) && !slices.Contains(add, e) {
			add = append(add, e)
			restored[e.key] = true
		}
	}
	data, err = editGitConfig(old, drop, add)
	if err != nil {
		return nil, nil, nil, err
	}
	uid, _, owned := fileOwner(fi)
	for _, k := range keys {
		t := configTaken(d.path, name, k, bad[k])
		if owned {
			t.UID = uid
		}
		if d.keep == nil {
			return nil, nil, nil, errNoPlace
		}
		if err := d.keep(t); err != nil {
			return nil, nil, nil, err
		}
		t.Content = nil
		taken = append(taken, *t)
		changed = append(changed, restored[k])
	}
	if err := replaceConfig(d.root, f, lock, name, data, fi.Mode().Perm(), fi); err != nil {
		return nil, nil, nil, err
	}
	done = true
	return taken, changed, data, nil
}

// accepts tells if the guard leaves the dangerous variable e of the config
// file name as it is: a value of the snapshot, also of the other config file
// (git sparse-checkout moves values between them), a value that only selects a
// common program, or the work tree of a submodule.
func (d *dirGuard) accepts(name string, e cfgEntry) bool {
	for _, st := range d.configs {
		if slices.Contains(st.trusted, e) {
			return true
		}
	}
	return isHarmless(e) || d.ownWorktree(e)
}

// trust is GitGuard.Trust. The caller holds checkMu.
func (g *guard) trust(t TakenFile) bool {
	real, err := filepath.Abs(t.GitDir)
	if err != nil || g.closed {
		return false
	}
	for _, d := range g.dirs {
		if d.path != real {
			continue
		}
		if t.Key != "" {
			st := d.configs[t.File]
			if st == nil {
				return false
			}
			for _, e := range parseGitConfig(t.Content) {
				if !slices.Contains(st.trusted, e) {
					st.trusted = append(st.trusted, e)
				}
			}
			return true
		}
		return d.trustHook(t)
	}
	return false
}

// trustHook puts a hook and its parent folders into the snapshot. The content
// comes from t and not from the disk, where the agent can write.
func (d *dirGuard) trustHook(t TakenFile) bool {
	if !hookPath(t.File) {
		return false
	}
	e := &hookEntry{kind: kindFile, mode: t.Mode.Perm(), size: int64(len(t.Content)), content: t.Content, sum: sha256.Sum256(t.Content)}
	if t.Mode&fs.ModeSymlink != 0 {
		e = &hookEntry{kind: kindSymlink, target: t.Target}
	}
	now, err := scanEntry(d.root, t.File, false, false)
	if err != nil {
		return false
	}
	// Windows keeps only a part of the mode, and Linux gives a link its own.
	e.mode, e.uid, e.gid, e.owner = now.mode, now.uid, now.gid, now.owner
	if d.hooks == nil {
		d.hooks = hookTree{}
	}
	for dir := path.Dir(t.File); dir != "."; dir = path.Dir(dir) {
		if d.hooks[dir] != nil {
			continue
		}
		p, err := scanEntry(d.root, dir, false, false)
		if err != nil || p.kind != kindDir {
			return false
		}
		d.hooks[dir] = p
	}
	d.hooks[t.File] = e
	return true
}

// hookPath tells if rel is a clean path below hooks/.
func hookPath(rel string) bool {
	return strings.HasPrefix(rel, hooksName+"/") && path.Clean(rel) == rel && filepath.IsLocal(filepath.FromSlash(rel))
}

// putBack is PutBack.
func putBack(t TakenFile, roots []string, keep func(*TakenFile) error) (*TakenFile, error) {
	root, err := OpenGitDir(t.GitDir, roots)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if t.Key != "" {
		return putBackConfig(root, t, keep)
	}
	if !hookPath(t.File) {
		return nil, fmt.Errorf("bad hook path %q", t.File)
	}
	if err := root.MkdirAll(path.Dir(t.File), 0o755); err != nil {
		return nil, err
	}
	var old *TakenFile
	switch fi, err := root.Lstat(t.File); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case fi.IsDir():
		return nil, &fs.PathError{Op: "restore", Path: t.File, Err: fs.ErrExist}
	default:
		if old, err = TakeHook(root, t.GitDir, t.File, keep); err != nil {
			return nil, err
		}
	}
	if t.Mode&fs.ModeSymlink != 0 {
		return old, root.Symlink(t.Target, t.File)
	}
	return old, restoreEntry(root, t.File, &hookEntry{kind: kindFile, mode: t.Mode.Perm(), size: int64(len(t.Content)), content: t.Content})
}

// putBackConfig writes the values of t again in the config file, in the place
// of the other values of the key.
func putBackConfig(root *os.Root, t TakenFile, keep func(*TakenFile) error) (*TakenFile, error) {
	if !slices.Contains(configFiles, t.File) {
		return nil, fmt.Errorf("bad config file %q", t.File)
	}
	es := parseGitConfig(t.Content)
	if len(es) == 0 || slices.ContainsFunc(es, func(e cfgEntry) bool { return e.key != t.Key }) {
		return nil, errors.New("the copy does not have the values of the key " + t.Key)
	}
	lock := t.File + ".lock"
	f, err := root.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil, errConfigLocked
	}
	if err != nil {
		return nil, err
	}
	done := false
	defer func() {
		f.Close()
		if !done {
			_ = root.Remove(lock)
		}
	}()
	mode := fs.FileMode(0o644)
	var data []byte
	fi, err := root.Lstat(t.File)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		var link string
		var ok bool
		if data, link, ok = readConfig(root, t.File); !ok || link != "" || fi.Size() >= maxConfigFile {
			return nil, errors.New("the config file cannot be read")
		}
		mode = fi.Mode().Perm()
	}
	same := func(e cfgEntry) bool { return e.key == t.Key }
	var replaced []cfgEntry
	for _, e := range parseGitConfig(data) {
		if same(e) {
			replaced = append(replaced, e)
		}
	}
	if slices.Equal(replaced, es) {
		return nil, nil
	}
	if data, err = editGitConfig(data, same, es); err != nil {
		return nil, err
	}
	var old *TakenFile
	if len(replaced) > 0 {
		old = configTaken(t.GitDir, t.File, t.Key, replaced)
		if keep == nil {
			return nil, errNoPlace
		}
		if err := keep(old); err != nil {
			return nil, err
		}
		old.Content = nil
	}
	if err := replaceConfig(root, f, lock, t.File, data, mode, fi); err != nil {
		return nil, err
	}
	done = true
	return old, nil
}

// configTaken makes the TakenFile of the values es of a config key.
func configTaken(gitDir, name, key string, es []cfgEntry) *TakenFile {
	c := writeGitConfig(es)
	return &TakenFile{GitDir: gitDir, File: name, Key: key, Mode: 0o600, Content: c, Size: int64(len(c)), SHA256: hashText(c), UID: -1}
}

// replaceConfig writes data into the lock file f and renames it to the config
// file name. fi is the Lstat of the old file, or nil: the new file gets its
// owner.
func replaceConfig(root *os.Root, f *os.File, lock, name string, data []byte, mode fs.FileMode, fi fs.FileInfo) error {
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if fi != nil {
		if uid, gid, ok := fileOwner(fi); ok {
			_ = root.Lchown(lock, uid, gid)
		}
	}
	if err := root.Chmod(lock, mode); err != nil {
		return err
	}
	return root.Rename(lock, name)
}
