package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/itbm/sandpit/internal/events"
)

// Guard timing. Tests change them.
var (
	guardInterval = 10 * time.Second
	guardDebounce = 200 * time.Millisecond
)

const (
	hooksName = "hooks"
	// maxHookFile is the largest hook file whose content the snapshot
	// keeps. A larger file is compared by hash and cannot be restored.
	maxHookFile = 1 << 20
	// maxHookBytes limits the content that the snapshot keeps in total.
	maxHookBytes = 16 << 20
	// maxHookEntries limits the entries that a scan of a hooks folder reads.
	maxHookEntries = 4096
	// maxConfigFile limits the bytes of a config file that the guard reads.
	maxConfigFile = 4 << 20
	// maxAlertsPerCheck limits the hook alerts of one check.
	maxAlertsPerCheck = 20
)

// configFiles are the config files in a Git directory that Git reads.
var configFiles = []string{"config", "config.worktree"}

type entryKind int

const (
	kindDir entryKind = iota + 1
	kindFile
	kindSymlink
	kindOther
)

// hookEntry is one file or folder under hooks/.
type hookEntry struct {
	kind     entryKind
	mode     fs.FileMode // permission bits with setuid, setgid and sticky
	size     int64
	sum      [32]byte
	content  []byte // nil when the file is too large
	target   string // symbolic link target
	uid, gid int
	owner    bool
}

// hookTree maps a path relative to the Git directory ("hooks",
// "hooks/pre-commit") to its entry. A nil tree means that hooks/ does not
// exist.
type hookTree map[string]*hookEntry

type configState struct {
	sum     [32]byte
	read    bool
	symlink string
	// known are the dangerous "key\x00value" pairs that the guard saw.
	known map[string]bool
}

// dirGuard guards one Git directory.
type dirGuard struct {
	path string
	// root is the Git directory as it was at the snapshot. All writes go
	// through it, so that they never leave the Git directory.
	root    *os.Root
	id      [2]uint64
	hasID   bool
	hooks   hookTree
	configs map[string]*configState
	// replaced is the alert state for a Git directory that was moved or
	// replaced.
	replaced bool
}

type guard struct {
	alert func(Alert)
	dirs  []*dirGuard
	mu    sync.Mutex
	state guardState
}

type guardState int

const (
	guardIdle guardState = iota
	guardRunning
	guardDone
)

func newGitGuard(gitDirs []string, alert func(Alert)) (*GitGuard, error) {
	if alert == nil {
		alert = func(Alert) {}
	}
	g := &guard{alert: alert}
	seen := map[string]bool{}
	for _, d := range gitDirs {
		if d == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			g.close()
			return nil, err
		}
		// Guard the real folder, so that a link that the user made (for
		// example ".git -> ../store/repo.git") does not look like a change.
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		dg, err := newDirGuard(abs)
		if err != nil {
			g.close()
			return nil, err
		}
		g.dirs = append(g.dirs, dg)
	}
	return &GitGuard{impl: g}, nil
}

func newDirGuard(p string) (*dirGuard, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("git guard: %s is not a folder", p)
	}
	root, err := os.OpenRoot(p)
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	dg := &dirGuard{path: p, root: root, configs: map[string]*configState{}}
	if st, err := root.Stat("."); err == nil {
		dg.id, dg.hasID = fileID(st)
	}
	hooks, err := scanHooks(root, true)
	if err != nil {
		root.Close()
		return nil, fmt.Errorf("git guard: snapshot %s: %w", filepath.Join(p, hooksName), err)
	}
	dg.hooks = hooks
	for _, name := range configFiles {
		st := &configState{known: map[string]bool{}}
		if data, link, ok := readConfig(root, name); ok {
			st.sum, st.read, st.symlink = sha256.Sum256(data), true, link
			for _, e := range dangerousEntries(data) {
				st.known[e.key+"\x00"+e.value] = true
			}
		}
		dg.configs[name] = st
	}
	return dg, nil
}

func (g *guard) close() {
	for _, d := range g.dirs {
		d.root.Close()
	}
}

func (g *guard) run(ctx context.Context) error {
	g.mu.Lock()
	switch g.state {
	case guardRunning:
		g.mu.Unlock()
		return errors.New("git guard: Run is already running")
	case guardDone:
		g.mu.Unlock()
		return errors.New("git guard: Run has ended; make a new guard")
	}
	g.state = guardRunning
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.state = guardDone
		g.close()
		g.mu.Unlock()
	}()

	w, err := fsnotify.NewWatcher()
	var evc <-chan fsnotify.Event
	var errc <-chan error
	if err == nil {
		defer w.Close()
		evc, errc = w.Events, w.Errors
	}
	// Check once at the start, for changes after the snapshot.
	g.checkAll()
	g.watch(w)

	ticker := time.NewTicker(guardInterval)
	defer ticker.Stop()
	var timer *time.Timer
	var timerC <-chan time.Time
	pending := map[*dirGuard]bool{}
	schedule := func(d ...*dirGuard) {
		for _, x := range d {
			pending[x] = true
		}
		if timer == nil {
			// A fixed delay from the first event, so that a stream of
			// events cannot delay the check for ever.
			timer = time.NewTimer(guardDebounce)
			timerC = timer.C
		}
	}
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return nil
		case ev, ok := <-evc:
			if !ok {
				evc = nil
				continue
			}
			if d := g.match(ev.Name); d != nil {
				schedule(d)
			}
		case _, ok := <-errc:
			if !ok {
				errc = nil
				continue
			}
			// The watcher lost events. Check everything.
			schedule(g.dirs...)
		case <-timerC:
			timer, timerC = nil, nil
			for _, d := range g.dirs {
				if pending[d] {
					d.check(g.alert)
				}
			}
			clear(pending)
			g.watch(w)
		case <-ticker.C:
			g.checkAll()
			g.watch(w)
		}
	}
}

func (g *guard) checkAll() {
	for _, d := range g.dirs {
		d.check(g.alert)
	}
}

// match returns the guard of the Git directory that an event path is in,
// when the event can change hooks or config.
func (g *guard) match(name string) *dirGuard {
	for _, d := range g.dirs {
		rel, err := filepath.Rel(d.path, name)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || rel == hooksName || strings.HasPrefix(rel, hooksName+"/") {
			return d
		}
		for _, c := range configFiles {
			if rel == c || strings.HasPrefix(rel, c+".") {
				return d
			}
		}
	}
	return nil
}

// watch adds watches for each Git directory, its hooks folder and the
// subfolders. It adds only real folders, never symbolic links.
func (g *guard) watch(w *fsnotify.Watcher) {
	if w == nil {
		return
	}
	for _, d := range g.dirs {
		if !d.samePath() {
			continue
		}
		_ = w.Add(d.path)
		fi, err := d.root.Lstat(hooksName)
		if err != nil || !fi.IsDir() {
			continue
		}
		tree, err := scanHooks(d.root, false)
		if err != nil {
			continue
		}
		for rel, e := range tree {
			if e.kind == kindDir {
				_ = w.Add(filepath.Join(d.path, filepath.FromSlash(rel)))
			}
		}
	}
}

// samePath tells if the path of the Git directory still names the folder
// of the snapshot.
func (d *dirGuard) samePath() bool {
	fi, err := os.Lstat(d.path)
	if err != nil || !fi.IsDir() {
		return false
	}
	if !d.hasID {
		return true
	}
	id, ok := fileID(fi)
	return !ok || id == d.id
}

func (d *dirGuard) check(alert func(Alert)) {
	d.checkReplaced(alert)
	d.checkHooks(alert)
	d.checkConfigs(alert)
}

// checkReplaced alerts once when the Git directory path no longer names
// the folder of the snapshot. Git on the host then uses another folder,
// which can have hooks and config from the agent.
func (d *dirGuard) checkReplaced(alert func(Alert)) {
	if d.samePath() {
		d.replaced = false
		return
	}
	if d.replaced {
		return
	}
	d.replaced = true
	alert(Alert{
		Kind: events.AlertGitConfig,
		Message: fmt.Sprintf("The Git directory %s was removed or replaced while the sandbox ran. Git on the host can run "+
			"hooks and commands from a new directory there. Examine it before you use Git in this repository.", d.path),
		Details: map[string]string{"git_dir": d.path, "change": "replaced"},
	})
}

// checkHooks compares hooks/ with the snapshot and restores it.
func (d *dirGuard) checkHooks(alert func(Alert)) {
	cur, err := scanHooks(d.root, false)
	if err != nil {
		// For example too many files: replace the whole folder.
		if rerr := d.root.RemoveAll(hooksName); rerr != nil {
			return
		}
		alert(Alert{
			Kind: events.AlertGitHookRestored,
			Message: fmt.Sprintf("Sandpit replaced the Git hooks folder %s with its original content, because it could not read the folder (%v).",
				filepath.Join(d.path, hooksName), err),
			Details: map[string]string{"git_dir": d.path, "action": "replaced"},
		})
		cur = nil
	}
	if hooksEqual(d.root, cur, d.hooks) {
		return
	}
	alerts := 0
	hooksDir := filepath.Join(d.path, hooksName)
	send := func(rel, action string) {
		alerts++
		if alerts > maxAlertsPerCheck {
			return
		}
		name := strings.TrimPrefix(rel, hooksName+"/")
		var msg string
		switch {
		case rel == hooksName && action == "removed":
			msg = fmt.Sprintf("Sandpit removed the Git hooks folder %s, which was added.", hooksDir)
		case rel == hooksName:
			msg = fmt.Sprintf("Sandpit restored the Git hooks folder %s.", hooksDir)
		case action == "removed":
			msg = fmt.Sprintf("Sandpit removed the Git hook %q, which was added to %s.", name, hooksDir)
		case action == "lost":
			msg = fmt.Sprintf("Sandpit removed the changed Git hook %q in %s, but could not restore the original.", name, hooksDir)
		default:
			msg = fmt.Sprintf("Sandpit restored the Git hook %q in %s.", name, hooksDir)
		}
		alert(Alert{
			Kind:    events.AlertGitHookRestored,
			Message: msg,
			Details: map[string]string{"git_dir": d.path, "file": name, "action": action},
		})
	}

	// Remove what the snapshot does not have, deepest paths first.
	var extra []string
	for rel := range cur {
		if _, ok := d.hooks[rel]; !ok {
			extra = append(extra, rel)
		}
	}
	sort.Slice(extra, func(i, j int) bool {
		return depth(extra[i]) > depth(extra[j]) || (depth(extra[i]) == depth(extra[j]) && extra[i] < extra[j])
	})
	for _, rel := range extra {
		if err := d.root.RemoveAll(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if cur[rel].kind != kindDir || rel == hooksName {
			send(rel, "removed")
		}
	}

	// Restore what changed or is missing, parents first.
	var want []string
	for rel := range d.hooks {
		want = append(want, rel)
	}
	sort.Slice(want, func(i, j int) bool {
		return depth(want[i]) < depth(want[j]) || (depth(want[i]) == depth(want[j]) && want[i] < want[j])
	})
	for _, rel := range want {
		snap := d.hooks[rel]
		now, err := scanEntry(d.root, rel, false)
		if err == nil && entryEqual(d.root, rel, now, snap) {
			continue
		}
		if err == nil && now.kind == kindDir && snap.kind == kindDir {
			// Only the mode of the folder changed.
			_ = d.root.Chmod(rel, snap.mode)
			continue
		}
		if err == nil {
			if err := d.root.RemoveAll(rel); err != nil {
				continue
			}
		}
		if err := restoreEntry(d.root, rel, snap); err != nil {
			if snap.kind != kindDir {
				send(rel, "lost")
			}
			continue
		}
		if snap.kind != kindDir || rel == hooksName {
			send(rel, "restored")
		}
	}
	if alerts > maxAlertsPerCheck {
		alert(Alert{
			Kind:    events.AlertGitHookRestored,
			Message: fmt.Sprintf("Sandpit restored %d more Git hook files in %s.", alerts-maxAlertsPerCheck, hooksDir),
			Details: map[string]string{"git_dir": d.path},
		})
	}
}

// checkConfigs alerts for each new dangerous variable in the config files.
// It does not change the files.
func (d *dirGuard) checkConfigs(alert func(Alert)) {
	for _, name := range configFiles {
		st := d.configs[name]
		data, link, ok := readConfig(d.root, name)
		if !ok {
			st.read = false
			continue
		}
		file := filepath.Join(d.path, name)
		if link != "" && link != st.symlink {
			alert(Alert{
				Kind: events.AlertGitConfig,
				Message: fmt.Sprintf("The Git config %s is now a symbolic link. Git on the host reads the file that it points to. "+
					"Examine it before you use Git in this repository.", file),
				Details: map[string]string{"git_dir": d.path, "file": name, "change": "symlink"},
			})
		}
		st.symlink = link
		sum := sha256.Sum256(data)
		if st.read && sum == st.sum {
			continue
		}
		st.sum, st.read = sum, true
		var keys []string
		seen := map[string]bool{}
		for _, e := range dangerousEntries(data) {
			k := e.key + "\x00" + e.value
			if st.known[k] {
				continue
			}
			st.known[k] = true
			if !seen[e.key] {
				seen[e.key] = true
				keys = append(keys, e.key)
			}
		}
		for _, key := range keys {
			alert(Alert{
				Kind: events.AlertGitConfig,
				Message: fmt.Sprintf("The Git config %s has a new value for %s. This key can run commands on the host when you next use Git "+
					"in this repository. Examine the file before you use Git.", file, key),
				Details: map[string]string{"git_dir": d.path, "file": name, "key": key},
			})
		}
	}
}

// readConfig reads a config file in the Git directory. link is the target
// when the file is a symbolic link. It reads only inside the root.
func readConfig(root *os.Root, name string) (data []byte, link string, ok bool) {
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, "", false
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		link, _ = root.Readlink(name)
		if link == "" {
			link = "?"
		}
	} else if !fi.Mode().IsRegular() {
		return nil, "", false
	}
	f, err := root.Open(name)
	if err != nil {
		// A link out of the Git directory cannot be read. Report the link.
		return nil, link, link != ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, link, link != ""
	}
	data, err = io.ReadAll(io.LimitReader(f, maxConfigFile))
	if err != nil {
		return nil, link, link != ""
	}
	return data, link, true
}

// scanHooks reads the hooks folder. With keep, it keeps file contents for
// a restore.
func scanHooks(root *os.Root, keep bool) (hookTree, error) {
	top, err := scanEntry(root, hooksName, keep)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tree := hookTree{hooksName: top}
	if top.kind != kindDir {
		return tree, nil
	}
	budget := int64(maxHookBytes)
	var walk func(dir string) error
	walk = func(dir string) error {
		f, err := root.Open(dir)
		if err != nil {
			return err
		}
		names, err := f.Readdirnames(maxHookEntries + 1)
		f.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		sort.Strings(names)
		for _, n := range names {
			if len(tree) > maxHookEntries {
				return errors.New("too many files")
			}
			rel := path.Join(dir, n)
			e, err := scanEntry(root, rel, keep && budget > 0)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if e.content != nil {
				budget -= int64(len(e.content))
				if budget < 0 {
					e.content = nil
				}
			}
			tree[rel] = e
			if e.kind == kindDir {
				if err := walk(rel); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(hooksName); err != nil {
		return nil, err
	}
	return tree, nil
}

// scanEntry reads one entry without following a symbolic link.
func scanEntry(root *os.Root, rel string, keep bool) (*hookEntry, error) {
	fi, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	e := &hookEntry{mode: fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky), size: fi.Size()}
	e.uid, e.gid, e.owner = fileOwner(fi)
	switch {
	case fi.IsDir():
		e.kind = kindDir
	case fi.Mode()&fs.ModeSymlink != 0:
		e.kind = kindSymlink
		e.target, err = root.Readlink(rel)
		if err != nil {
			return nil, err
		}
	case fi.Mode().IsRegular():
		e.kind = kindFile
		if keep {
			if fi.Size() <= maxHookFile {
				b, sum, err := readHook(root, rel, maxHookFile)
				if err != nil {
					return nil, err
				}
				e.content, e.sum, e.size = b, sum, int64(len(b))
			} else {
				_, sum, err := readHook(root, rel, -1)
				if err != nil {
					return nil, err
				}
				e.sum = sum
			}
		}
	default:
		e.kind = kindOther
	}
	return e, nil
}

// readHook reads a regular file. It refuses a file that is not the entry
// that Lstat sees, so that it never follows a symbolic link. limit < 0
// hashes the file and keeps no content.
func readHook(root *os.Root, rel string, limit int64) ([]byte, [32]byte, error) {
	var zero [32]byte
	lfi, err := root.Lstat(rel)
	if err != nil {
		return nil, zero, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, zero, errors.New("not a regular file")
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, zero, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(lfi, st) {
		return nil, zero, errors.New("the file changed while it was read")
	}
	if limit < 0 {
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return nil, zero, err
		}
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		return nil, sum, nil
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, zero, err
	}
	if int64(len(b)) > limit {
		return nil, zero, errors.New("the file grew while it was read")
	}
	return b, sha256.Sum256(b), nil
}

// hooksEqual compares a scan with the snapshot, with the content hash of
// each file.
func hooksEqual(root *os.Root, cur, snap hookTree) bool {
	if (cur == nil) != (snap == nil) || len(cur) != len(snap) {
		return false
	}
	for rel, c := range cur {
		s, ok := snap[rel]
		if !ok || !entryEqual(root, rel, c, s) {
			return false
		}
	}
	return true
}

func shallowEqual(a, b *hookEntry) bool {
	if a.kind != b.kind || a.mode != b.mode {
		return false
	}
	switch a.kind {
	case kindFile:
		return a.size == b.size
	case kindSymlink:
		return a.target == b.target
	}
	return true
}

// entryEqual compares an entry on disk with the snapshot, with the
// content hash for files.
func entryEqual(root *os.Root, rel string, now, snap *hookEntry) bool {
	if !shallowEqual(now, snap) {
		return false
	}
	if now.kind != kindFile {
		return true
	}
	_, sum, err := readHook(root, rel, -1)
	return err == nil && sum == snap.sum
}

// restoreEntry makes an entry of the snapshot again. The path must not
// exist.
func restoreEntry(root *os.Root, rel string, e *hookEntry) error {
	switch e.kind {
	case kindDir:
		if err := root.Mkdir(rel, 0o700); err != nil {
			return err
		}
	case kindSymlink:
		if err := root.Symlink(e.target, rel); err != nil {
			return err
		}
	case kindFile:
		if e.content == nil && e.size > 0 {
			return errors.New("no content in the snapshot")
		}
		f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, bytes.NewReader(e.content)); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	default:
		return errors.New("cannot restore this file type")
	}
	if e.owner {
		_ = root.Lchown(rel, e.uid, e.gid)
	}
	if e.kind != kindSymlink {
		return root.Chmod(rel, e.mode)
	}
	return nil
}

func depth(rel string) int { return strings.Count(rel, "/") }
