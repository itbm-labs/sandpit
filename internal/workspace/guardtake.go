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
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
)

// The guard never deletes a hook or a config value with no copy: the user can
// have added it, for example with "pre-commit install". The guard first
// renames the hook to a name that Git does not use. Then it gives the content
// to GuardConfig.Keep, and removes the renamed file only when Keep has the
// copy.

// Actions of a guard (Details["action"] and TakenFile.Action). The others are
// found, failed and moved.
const (
	actionRemoved  = "removed"
	actionRestored = "restored"
	// actionLost: the guard removed a changed file, and it has no content for a
	// restore.
	actionLost = "lost"
)

// errNoPlace tells that GuardConfig.Keep is not set.
var errNoPlace = errors.New("there is no place for a copy")

// errTooLarge tells that a file is too large for GuardConfig.Keep.
var errTooLarge = errors.New("the file is too large for a copy")

// asideLast is the number in the last name of asideName.
var asideLast atomic.Int64

// asideName returns a new name in a Git directory for the entry name. Git
// does not use it. The clock of Windows can stand still for 16 ms, so the name
// has a later time than the last name.
func asideName(name string) string {
	for {
		last := asideLast.Load()
		if n := max(time.Now().UnixNano(), last+1); asideLast.CompareAndSwap(last, n) {
			return fmt.Sprintf("%s%s-%d", quarantinePrefix, name, n)
		}
	}
}

// TakeHook takes the entry rel ("hooks/pre-push") out of the hooks folder of
// the Git directory gitDir, which is open as root. It gives a file or a
// symbolic link to keep. When keep is nil or fails, the entry stays in the Git
// directory under another name (TakenFile.InGitDir).
//
// It removes a folder only when the folder is empty, and a device, a FIFO or
// a socket with no copy, because it has no content. The result is then nil.
// action is for TakenFile.Action. The error is fs.ErrNotExist when there is no
// entry.
func TakeHook(root *os.Root, gitDir, rel, action string, keep func(*TakenFile) error) (*TakenFile, error) {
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
	t := &TakenFile{GitDir: gitDir, File: rel, Action: action, UID: -1}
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
	case t.InGitDir && t.Copy == "":
		return "" // Not known yet.
	case t.InGitDir && t.Key != "":
		return " The value is now in " + t.Copy + ", where Git does not use it."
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

// HookMessage is the text of the alert for the entry rel ("hooks/pre-push") of
// the Git directory gitDir. action is what the guard did: removed, restored, or
// lost when it has no content for a restore. outage tells that no daemon ran at
// the time of the change. t is the copy, or nil.
func HookMessage(gitDir, rel, action string, outage bool, t *TakenFile) string {
	dir := filepath.Join(gitDir, hooksName)
	name := strings.TrimPrefix(rel, hooksName+"/")
	added, changed := "", ""
	if outage {
		added = " while the daemon was not running"
		changed = ", which changed" + added
	}
	switch {
	case rel == hooksName && action == actionRemoved:
		return fmt.Sprintf("Sandpit removed the Git hooks folder %s, which was added%s.", dir, added)
	case rel == hooksName:
		return fmt.Sprintf("Sandpit restored the Git hooks folder %s%s.", dir, changed)
	case action == actionRemoved:
		return fmt.Sprintf("Sandpit removed the Git hook %q, which was added to %s%s.%s", name, dir, added, t.CopyText())
	case action == actionLost:
		return fmt.Sprintf("Sandpit removed the changed Git hook %q in %s, but could not restore the original.%s", name, dir, t.ChangedCopyText())
	}
	return fmt.Sprintf("Sandpit restored the Git hook %q in %s%s.%s", name, dir, changed, t.ChangedCopyText())
}

// Message is the text of the alert for t.
func (t *TakenFile) Message() string {
	if t.Key == "" {
		return HookMessage(t.GitDir, t.File, t.Action, false, t)
	}
	file := filepath.Join(t.GitDir, t.File)
	msg := fmt.Sprintf("Sandpit removed the new value of %s from the Git config %s.", t.Key, file)
	if t.Action == actionRestored {
		msg = fmt.Sprintf("Sandpit restored the value of %s in the Git config %s.", t.Key, file)
	}
	return msg + " This key can run commands on the host, or make Git write files outside the work tree." + t.CopyText()
}

// MoreHooksAlert is the alert for the hooks that have no alert event of their
// own, because one check of a Git directory changed too many. n has their
// numbers by action.
func MoreHooksAlert(gitDir string, n map[string]int) Alert {
	removed, restored := n[actionRemoved]+n[actionLost], n[actionRestored]
	did, action := "", actionRemoved
	switch {
	case restored == 0:
		did = fmt.Sprintf("removed %d more Git hook files from", removed)
	case removed == 0:
		did, action = fmt.Sprintf("restored %d more Git hook files in", restored), actionRestored
	default:
		did = fmt.Sprintf("removed %d more and restored %d more Git hook files in", removed, restored)
	}
	return Alert{
		Kind:    events.AlertGitHookRestored,
		Message: fmt.Sprintf("Sandpit %s %s.", did, filepath.Join(gitDir, hooksName)),
		Details: map[string]string{"git_dir": gitDir, "action": action},
	}
}

// takeHook takes an entry out of the hooks folder (TakeHook). action is for
// TakenFile.Action. ok is false when the entry is gone: its writer, or the
// guard of another sandbox, removed it. A folder that got a new file after the
// scan gives an error, and the guard then scans again.
func (d *dirGuard) takeHook(rel, action string) (t *TakenFile, ok bool, err error) {
	t, err = TakeHook(d.root, d.path, rel, action, d.keep)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return t, err == nil, err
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
		if old, err = TakeHook(root, t.GitDir, t.File, "", keep); err != nil {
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
	l, err := lockConfig(root, t.File, false)
	if err != nil {
		return nil, err
	}
	defer l.close()
	mode := fs.FileMode(0o644)
	var data []byte
	fi, err := root.Lstat(t.File)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		c, ok := readConfig(root, t.File)
		if !ok || c.link != "" || c.large {
			return nil, errors.New("the config file cannot be read")
		}
		data, mode = c.data, fi.Mode().Perm()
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
	if err := l.write(data, mode, fi); err != nil {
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
	if err := l.commit(); err != nil {
		return nil, err
	}
	return old, nil
}
