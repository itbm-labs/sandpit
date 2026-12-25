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
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/fswatch"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

// Guard timing. Tests change them.
var (
	guardInterval = 10 * time.Second
	guardDebounce = 200 * time.Millisecond
	// discoverEvery is the number of intervals between two walks of the
	// roots for new Git directories.
	discoverEvery = 3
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
	// maxTakenFile limits the file that the guard gives to GuardConfig.Keep.
	// A larger file stays in the Git directory under another name.
	maxTakenFile = 16 << 20
	// configLockWait is the time that the guard waits for the lock file of a
	// config file. Git removes its lock within a moment, so an older one stays
	// from a Git process that stopped, or the agent holds it.
	configLockWait = 5 * time.Second
	// maxAlertsPerCheck limits the hook alerts of one check.
	maxAlertsPerCheck = 20
	// quarantinePrefix starts the name of a hooks folder that the guard
	// moved away.
	quarantinePrefix = "sandpit-quarantine-"
)

// errNoContent is the error of a restore of a file whose content the
// snapshot does not have.
var errNoContent = errors.New("no content in the snapshot")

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
	// trusted are the dangerous variables of the snapshot, and the ones that
	// the user trusted later (trust).
	trusted []cfgEntry
	// known are the dangerous variables that the file had at the last check.
	// A variable that is not trusted and that comes back after it was removed
	// alerts again.
	known []cfgEntry
	// locked is the time of the first check that found the lock file of Git,
	// or zero.
	locked time.Time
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
	// primary is set for a Git directory that the caller gave in Dirs.
	// When its path names another folder, the guard sends an alert. A
	// Git directory that the guard found is dropped instead, and a search
	// finds the new folder.
	primary bool
	// submodule is set for a Git directory under modules/ of another Git
	// directory. Git gives it a core.worktree in the superproject.
	submodule bool
	// roots are the folders that the sandbox can write.
	roots []string
	// replaced is the alert state for a Git directory that was moved or
	// replaced.
	replaced bool
	// hooksFailed is set while the guard can neither read nor move away
	// the hooks folder. It sends the alert once.
	hooksFailed bool
	// unwatch ends the file watches on the hooks folder. See
	// guard.unwatchHooks.
	unwatch func()
	// keep and revert are GuardConfig.Keep and RevertConfig.
	keep   func(TakenFile) (string, error)
	revert bool
}

type guard struct {
	// w has the file watches while run runs. It can be nil.
	w     *fswatch.Watcher
	alert func(Alert)
	dirs  []*dirGuard
	roots []searchRoot
	skip  []string
	// openFailed are the Git directories that the guard cannot open. It
	// sent an alert for each.
	openFailed map[string]bool
	// incomplete is set after the alert for a search that stopped at its
	// bound.
	incomplete bool
	// keep, revert and known are GuardConfig.Keep, RevertConfig and Known.
	keep   func(TakenFile) (string, error)
	revert bool
	known  map[string]map[string][]byte
	mu     sync.Mutex
	state  guardState
	// checkMu protects dirs and the snapshots in them, and closed. A check
	// and a search hold it (see GitGuard.Hold).
	checkMu sync.Mutex
	closed  bool
}

type guardState int

const (
	guardIdle guardState = iota
	guardRunning
	guardDone
)

func newGitGuard(gitDirs []string, alert func(Alert)) (*GitGuard, error) {
	for _, d := range gitDirs {
		if d == "" {
			continue
		}
		fi, err := os.Stat(d)
		if err != nil {
			return nil, fmt.Errorf("git guard: %w", err)
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("git guard: %s is not a folder", d)
		}
	}
	return newGuard(GuardConfig{Dirs: gitDirs, Alert: alert}), nil
}

func newGuard(cfg GuardConfig) *GitGuard {
	alert := cfg.Alert
	if alert == nil {
		alert = func(Alert) {}
	}
	g := &guard{alert: alert, roots: openRoots(cfg.Roots), skip: cleanPaths(cfg.Skip), openFailed: map[string]bool{},
		keep: cfg.Keep, revert: cfg.RevertConfig, known: cfg.Known}
	for _, d := range cfg.Dirs {
		g.addDir(d, dirTrusted|dirPrimary)
	}
	for _, d := range cfg.Found {
		g.addDir(d, dirTrusted)
	}
	for _, d := range cfg.New {
		g.addDir(d, 0)
	}
	return &GitGuard{impl: g}
}

// Flags of addDir.
const (
	// dirTrusted: the snapshot keeps the hooks and the config values.
	dirTrusted = 1 << iota
	dirPrimary
	dirSubmodule
)

// addDir adds the guard of a Git directory. A Git directory that is not
// trusted must be in a root. It returns the new guard, or nil.
func (g *guard) addDir(p string, flags int) *dirGuard {
	if p == "" || len(g.dirs) >= maxGitDirs {
		return nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	// Guard the real folder, so that a link that the user made (for
	// example ".git -> ../store/repo.git") does not look like a change.
	real, err := realpath.Eval(abs)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			g.openFailedAlert(abs, err)
		}
		return nil
	}
	for _, d := range g.dirs {
		if d.path == real {
			return nil
		}
	}
	root, err := openGitDir(g.roots, real, flags&dirTrusted == 0)
	switch {
	case errors.Is(err, errOutside), errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return nil
	case err != nil:
		g.openFailedAlert(real, err)
		return nil
	}
	delete(g.openFailed, real)
	var id [2]uint64
	hasID := false
	if st, err := root.Stat("."); err == nil {
		if !st.IsDir() {
			root.Close()
			return nil
		}
		id, hasID = rootFileID(root, st)
	}
	if hasID {
		for _, d := range g.dirs {
			if d.hasID && d.id == id {
				root.Close()
				return nil
			}
		}
	}
	dg := &dirGuard{
		path: real, root: root, id: id, hasID: hasID, configs: map[string]*configState{},
		primary: flags&dirPrimary != 0, submodule: flags&dirSubmodule != 0,
		unwatch: func() { g.unwatchHooks(real) }, keep: g.keep, revert: g.revert,
	}
	for _, r := range g.roots {
		dg.roots = append(dg.roots, r.path)
	}
	dg.snapshot(flags&dirTrusted != 0, g.alert)
	if known, ok := g.known[real]; ok && flags&dirTrusted != 0 {
		// The values of an earlier snapshot: the first check finds each value
		// that is new since then.
		for name, st := range dg.configs {
			*st = configState{trusted: parseGitConfig(known[name])}
		}
	}
	g.dirs = append(g.dirs, dg)
	return dg
}

// openFailedAlert sends one alert for a Git directory that the guard
// cannot open.
func (g *guard) openFailedAlert(p string, err error) {
	if g.openFailed[p] {
		return
	}
	g.openFailed[p] = true
	g.alert(Alert{
		Kind: events.AlertGitHookRestored,
		Message: fmt.Sprintf("Sandpit cannot open the Git directory %s (%v), so it cannot verify or restore its hooks and config. "+
			"Git on the host can run hooks and commands from there. Do not run Git in this repository until you examine the folder.", p, err),
		Details: map[string]string{"git_dir": p, "action": "failed"},
	})
}

// snapshot takes the snapshot of the hooks and of the config files. A
// snapshot that is not trusted keeps only the hooks folder and its
// *.sample files, which Git never runs, and no config value, so that each
// dangerous config value alerts.
func (d *dirGuard) snapshot(trusted bool, alert func(Alert)) {
	hooks, err := scanHooks(d.root, true)
	if err != nil {
		// The guard cannot read the folder. Rootless, guest root can make
		// a folder that the user can search but not read or change. Move
		// it away, so that Git on the host does not use it.
		d.rebuildHooks(alert, err)
		hooks = nil
	}
	if !trusted {
		hooks = samplesOnly(hooks)
	}
	d.hooks = hooks
	for _, name := range configFiles {
		st := &configState{}
		if trusted {
			if data, link, ok := readConfig(d.root, name); ok {
				st.sum, st.read, st.symlink = sha256.Sum256(data), true, link
				st.known = dangerousEntries(data)
				st.trusted = slices.Clone(st.known)
			}
		}
		d.configs[name] = st
	}
}

// samplesOnly returns the hooks folder of a tree with only its *.sample
// files. It is nil when the tree has no hooks folder.
func samplesOnly(t hookTree) hookTree {
	top := t[hooksName]
	if top == nil || top.kind != kindDir {
		return nil
	}
	out := hookTree{hooksName: top}
	for rel, e := range t {
		name, ok := strings.CutPrefix(rel, hooksName+"/")
		if ok && !strings.Contains(name, "/") && strings.HasSuffix(name, ".sample") && e.kind == kindFile {
			out[rel] = e
		}
	}
	return out
}

// close closes the folders. The caller holds checkMu.
func (g *guard) close() {
	g.closed = true
	for _, d := range g.dirs {
		d.root.Close()
	}
	closeRoots(g.roots)
	g.roots = nil
}

// verified tells if the last check verified each Git directory.
func (g *guard) verified() bool {
	if len(g.openFailed) > 0 {
		return false
	}
	for _, d := range g.dirs {
		if d.hooksFailed {
			return false
		}
	}
	return true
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
		g.mu.Unlock()
		g.checkMu.Lock()
		g.close()
		g.checkMu.Unlock()
	}()

	if w, err := fswatch.New(); err == nil {
		g.w = w
		defer w.Close()
	}
	// Check once at the start, for changes after the snapshot. Add the
	// watches before the check: a change after a watch gives an event,
	// and the check sees a change before it. In the other order, a change
	// between the check and the watch waits for the next interval. The
	// watch after a check adds the folders that the check restored.
	g.checkMu.Lock()
	g.discover(true)
	g.watch()
	g.checkAll(false)
	g.watch()
	g.checkMu.Unlock()

	ticker := time.NewTicker(guardInterval)
	defer ticker.Stop()
	ticks := 0
	var timer *time.Timer
	var timerC <-chan time.Time
	pending := map[*dirGuard]bool{}
	search := false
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
			// A last search and check, so that a Git directory or a hook
			// of the last seconds does not stay.
			g.checkMu.Lock()
			g.discover(true)
			g.checkAll(true)
			g.checkMu.Unlock()
			return nil
		case <-g.w.Wake():
			names, err := g.w.Take()
			if err != nil {
				// The watcher lost events. Check everything.
				search = true
				schedule(g.dirs...)
			}
			for _, name := range names {
				if d, sub := g.match(name); d != nil {
					search = search || sub
					schedule(d)
				}
			}
		case <-timerC:
			timer, timerC = nil, nil
			g.checkMu.Lock()
			if search {
				added := g.discover(false)
				for _, d := range added {
					pending[d] = true
				}
				if len(added) > 0 {
					g.watch() // before the first check of the new ones
				}
				search = false
			}
			g.checkSome(pending, false)
			clear(pending)
			g.watch()
			g.checkMu.Unlock()
		case <-ticker.C:
			ticks++
			g.checkMu.Lock()
			if len(g.discover(ticks%discoverEvery == 0)) > 0 {
				g.watch() // before the first check of the new ones
			}
			g.checkAll(false)
			g.watch()
			g.checkMu.Unlock()
		}
	}
}

// checkOnce looks for new Git directories, checks each Git directory and
// closes the guard.
func (g *guard) checkOnce() bool {
	g.mu.Lock()
	if g.state != guardIdle {
		g.mu.Unlock()
		return false
	}
	g.state = guardDone
	g.mu.Unlock()
	g.checkMu.Lock()
	defer g.checkMu.Unlock()
	defer g.close()
	g.discover(true)
	g.checkAll(true)
	return g.verified()
}

func (g *guard) checkAll(last bool) {
	g.checkSome(nil, last)
}

// checkSome checks the Git directories in set, or all with a nil set. It
// drops the guard of a Git directory that it found and that is gone. last
// tells that no other check follows. The caller holds checkMu.
func (g *guard) checkSome(set map[*dirGuard]bool, last bool) {
	keep := g.dirs[:0]
	for _, d := range g.dirs {
		if set != nil && !set[d] {
			keep = append(keep, d)
			continue
		}
		if !d.check(g.alert, last) {
			d.root.Close()
			continue
		}
		keep = append(keep, d)
	}
	clear(g.dirs[len(keep):])
	g.dirs = keep
}

// discover adds the guards of new Git directories: the submodule and
// worktree Git directories under each guarded Git directory and, with
// walk, the Git directories in the roots. It returns the new guards. Their
// snapshot is not trusted.
func (g *guard) discover(walk bool) []*dirGuard {
	var added []*dirGuard
	if walk && len(g.roots) > 0 {
		w := &walker{roots: g.roots, skip: g.skip}
		for _, p := range w.walk() {
			if d := g.addDir(p, 0); d != nil {
				added = append(added, d)
			}
		}
		if (!w.complete || len(g.dirs) >= maxGitDirs) && !g.incomplete {
			g.incomplete = true
			var names []string
			for _, r := range g.roots {
				names = append(names, r.path)
			}
			g.alert(Alert{
				Kind: events.AlertGitConfig,
				Message: fmt.Sprintf("Sandpit did not look for Git repositories in all folders of %s, because there are too many folders or repositories. "+
					"It guards only the Git directories that it found. Examine the Git hooks and config of other repositories there before you use Git in them.",
					strings.Join(names, ", ")),
				Details: map[string]string{"change": "incomplete"},
			})
		}
	}
	for i := 0; i < len(g.dirs); i++ {
		d := g.dirs[i]
		for _, f := range subGitDirs(d.root, d.path) {
			flags := 0
			if f.submodule {
				flags = dirSubmodule
			}
			if nd := g.addDir(f.path, flags); nd != nil {
				added = append(added, nd)
			}
		}
	}
	return added
}

// match returns the guard of the Git directory that an event path is in,
// when the event can change hooks or config. sub is set when the event can
// add a submodule or worktree Git directory.
func (g *guard) match(name string) (d *dirGuard, sub bool) {
	for _, d := range g.dirs {
		rel, err := filepath.Rel(d.path, name)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || rel == hooksName || strings.HasPrefix(rel, hooksName+"/") {
			return d, false
		}
		if rel == "modules" || rel == "worktrees" {
			return d, true
		}
		for _, c := range configFiles {
			if rel == c || strings.HasPrefix(rel, c+".") {
				return d, false
			}
		}
	}
	return nil, false
}

// watch adds watches for each Git directory, its hooks folder and the
// subfolders. It adds only real folders, never symbolic links.
func (g *guard) watch() {
	if g.w == nil {
		return
	}
	for _, d := range g.dirs {
		if !d.samePath() {
			continue
		}
		_ = g.w.Add(d.path)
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
				_ = g.w.Add(filepath.Join(d.path, filepath.FromSlash(rel)))
			}
		}
	}
}

// unwatchHooks ends the watches on the hooks folder of the Git directory p
// and on its subfolders. A watch is an open handle on Windows, and Windows
// does not rename a folder while a handle on a subfolder of it is open. So
// the guard ends these watches before it moves a hooks folder away. The next
// call of watch adds them again.
func (g *guard) unwatchHooks(p string) {
	hooks := filepath.Join(p, hooksName)
	for _, name := range g.w.List() {
		if name == hooks || strings.HasPrefix(name, hooks+string(filepath.Separator)) {
			_ = g.w.Remove(name)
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
	id, ok := pathFileID(d.path, fi)
	return !ok || id == d.id
}

// check checks the Git directory. It returns false when the guard drops
// it: a Git directory that the guard found and that is gone or replaced.
func (d *dirGuard) check(alert func(Alert), last bool) bool {
	if !d.primary && !d.samePath() {
		return false
	}
	d.checkReplaced(alert)
	d.checkHooks(alert)
	d.checkConfigs(alert, last)
	return true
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

// checkHooks compares hooks/ with the snapshot and restores it. When it
// cannot read the folder, or cannot remove or write an entry, it moves the
// folder away and makes it again from the snapshot (rebuildHooks).
func (d *dirGuard) checkHooks(alert func(Alert)) {
	var err error
	// A program can add a file while the guard works on the folder, so the
	// guard scans again after an error.
	for range 3 {
		var cur hookTree
		if cur, err = scanHooks(d.root, false); err != nil {
			// For example too many files, or a folder that the user cannot
			// read: replace the whole folder.
			break
		}
		if hooksEqual(d.root, cur, d.hooks) {
			d.hooksFailed = false
			return
		}
		if err = d.fixHooks(alert, cur); err == nil {
			d.hooksFailed = false
			return
		}
	}
	d.rebuildHooks(alert, err)
}

// fixHooks takes the entries that the snapshot does not have out of hooks/,
// and writes again each entry that changed. It returns an error when it cannot
// remove or write an entry.
func (d *dirGuard) fixHooks(alert func(Alert), cur hookTree) error {
	alerts := 0
	hooksDir := filepath.Join(d.path, hooksName)
	send := func(rel, action string, t *TakenFile) {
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
			msg = fmt.Sprintf("Sandpit removed the Git hook %q, which was added to %s.%s", name, hooksDir, t.CopyText())
		case action == "lost":
			msg = fmt.Sprintf("Sandpit removed the changed Git hook %q in %s, but could not restore the original.%s", name, hooksDir, changedCopyText(t))
		default:
			msg = fmt.Sprintf("Sandpit restored the Git hook %q in %s.%s", name, hooksDir, changedCopyText(t))
		}
		alert(Alert{
			Kind:    events.AlertGitHookRestored,
			Message: msg,
			Details: map[string]string{"git_dir": d.path, "file": name, "action": action},
			Taken:   t,
		})
	}
	defer func() {
		if alerts > maxAlertsPerCheck {
			alert(Alert{
				Kind:    events.AlertGitHookRestored,
				Message: fmt.Sprintf("Sandpit restored %d more Git hook files in %s.", alerts-maxAlertsPerCheck, hooksDir),
				Details: map[string]string{"git_dir": d.path},
			})
		}
	}()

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
		t, err := d.takeHook(rel)
		if err != nil {
			return fmt.Errorf("remove %s: %w", rel, err)
		}
		if cur[rel].kind != kindDir || rel == hooksName {
			send(rel, "removed", t)
		}
	}
	return d.restoreHooks(send)
}

// changedCopyText is CopyText for a hook that changed.
func changedCopyText(t *TakenFile) string {
	if t == nil || t.Copy == "" {
		return ""
	}
	return " The changed hook is in " + t.Copy + "."
}

// restoreHooks writes each entry of the snapshot that changed or is
// missing, parents first. It reports a file whose content the snapshot
// does not have as "lost".
func (d *dirGuard) restoreHooks(send func(rel, action string, t *TakenFile)) error {
	var want []string
	for rel := range d.hooks {
		want = append(want, rel)
	}
	sort.Slice(want, func(i, j int) bool {
		return depth(want[i]) < depth(want[j]) || (depth(want[i]) == depth(want[j]) && want[i] < want[j])
	})
	for _, rel := range want {
		snap := d.hooks[rel]
		now, err := scanEntry(d.root, rel, false, false)
		if err == nil && entryEqual(d.root, rel, now, snap) {
			continue
		}
		if err == nil && now.kind == kindDir && snap.kind == kindDir {
			// Only the mode of the folder changed.
			if err := d.root.Chmod(rel, snap.mode); err != nil {
				return fmt.Errorf("chmod %s: %w", rel, err)
			}
			continue
		}
		var taken *TakenFile
		if err == nil {
			if d.sameContent(rel, now, snap) {
				// Only the mode changed: the snapshot is the copy.
				err = d.root.Remove(rel)
			} else {
				taken, err = d.takeHook(rel)
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove %s: %w", rel, err)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := restoreEntry(d.root, rel, snap); err != nil {
			if errors.Is(err, errNoContent) {
				send(rel, "lost", taken)
				continue
			}
			return fmt.Errorf("restore %s: %w", rel, err)
		}
		if snap.kind != kindDir || rel == hooksName {
			send(rel, "restored", taken)
		}
	}
	return nil
}

// sameContent tells if a file on disk has the content of the snapshot, and
// the snapshot can write it again.
func (d *dirGuard) sameContent(rel string, now, snap *hookEntry) bool {
	if now.kind != kindFile || snap.kind != kindFile || now.size != snap.size || snap.content == nil && snap.size > 0 {
		return false
	}
	_, sum, err := readHook(d.root, rel, -1)
	return err == nil && sum == snap.sum
}

// rebuildHooks moves hooks/ away and makes it again from the snapshot. When
// it can do neither, it sends one alert that the folder cannot be verified.
func (d *dirGuard) rebuildHooks(alert func(Alert), cause error) {
	hooksDir := filepath.Join(d.path, hooksName)
	if d.unwatch != nil {
		d.unwatch()
	}
	moved, err := MoveHooksAside(d.root)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		err = d.restoreHooks(func(rel, action string, _ *TakenFile) {
			if action == "lost" {
				name := strings.TrimPrefix(rel, hooksName+"/")
				alert(Alert{
					Kind:    events.AlertGitHookRestored,
					Message: fmt.Sprintf("Sandpit removed the changed Git hook %q in %s, but could not restore the original.", name, hooksDir),
					Details: map[string]string{"git_dir": d.path, "file": name, "action": "lost"},
				})
			}
		})
	}
	if err != nil {
		if !d.hooksFailed {
			d.hooksFailed = true
			alert(HooksFailedAlert(d.path, errors.Join(cause, err)))
		}
		return
	}
	d.hooksFailed = false
	if moved != "" {
		alert(HooksMovedAlert(d.path, moved, cause))
	}
}

// HooksFailedAlert is the alert for a hooks folder that Sandpit can
// neither verify nor restore. Its action is "failed".
func HooksFailedAlert(gitDir string, err error) Alert {
	hooksDir := filepath.Join(gitDir, hooksName)
	return Alert{
		Kind: events.AlertGitHookRestored,
		Message: fmt.Sprintf("Sandpit cannot verify or restore the Git hooks folder %s (%v). Git on the host can run hooks from it. "+
			"Do not run Git in this repository until you examine the folder, for example with: sudo ls -la %s", hooksDir, err, hooksDir),
		Details: map[string]string{"git_dir": gitDir, "action": "failed"},
	}
}

// HooksMovedAlert is the alert for a hooks folder that Sandpit moved away
// with MoveHooksAside, to the name moved. Its action is "moved".
func HooksMovedAlert(gitDir, moved string, cause error) Alert {
	hooksDir := filepath.Join(gitDir, hooksName)
	dst := filepath.Join(gitDir, moved)
	return Alert{
		Kind: events.AlertGitHookRestored,
		Message: fmt.Sprintf("Sandpit could not read or change the Git hooks folder %s (%v), so it moved the folder to %s, where Git does not use it, "+
			"and made the hooks folder again from its snapshot. Examine and remove %s; files of guest root in it need sudo to remove.",
			hooksDir, cause, dst, dst),
		Details: map[string]string{"git_dir": gitDir, "action": "moved", "moved_to": dst},
	}
}

// MoveHooksAside renames the hooks folder of the Git directory root to a
// new name that Git does not use, "sandpit-quarantine-hooks-<time>", and
// returns that name. A rename in the Git directory needs no right on the
// hooks folder itself on Linux, so it works for a folder of guest root that
// the user can neither read nor remove. macOS also needs the write right on
// the folder that it renames. When the Git directory or the hooks folder is
// not writable, MoveHooksAside gives the owner the write right and tries
// again.
func MoveHooksAside(root *os.Root) (string, error) {
	dst := asideName(hooksName)
	err := root.Rename(hooksName, dst)
	if err != nil && errors.Is(err, fs.ErrPermission) {
		if fi, serr := root.Stat("."); serr == nil {
			mode := fi.Mode()&(fs.ModePerm|fs.ModeSetgid) | 0o700
			if root.Chmod(".", mode) == nil {
				err = root.Rename(hooksName, dst)
			}
		}
	}
	if err != nil && errors.Is(err, fs.ErrPermission) {
		if fi, serr := root.Lstat(hooksName); serr == nil && fi.IsDir() {
			mode := fi.Mode()&(fs.ModePerm|fs.ModeSetgid) | 0o700
			if root.Chmod(hooksName, mode) == nil {
				err = root.Rename(hooksName, dst)
			}
		}
	}
	if err != nil {
		return "", err
	}
	return dst, nil
}

// checkConfigs finds each dangerous value in the config files that the file
// did not have at the last check and that is not trusted. With revert, it
// removes the value (revertConfig). Else, or when it cannot change the file,
// it only sends an alert.
func (d *dirGuard) checkConfigs(alert func(Alert), last bool) {
	for _, name := range configFiles {
		st := d.configs[name]
		data, link, ok := readConfig(d.root, name)
		if !ok {
			// A file that comes back alerts again.
			st.read, st.symlink, st.known, st.locked = false, "", nil, time.Time{}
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
		keys := d.newKeys(name, data)
		if len(keys) > 0 && d.revert && link == "" {
			taken, changed, now, err := d.revertConfig(name, last || !st.locked.IsZero() && time.Since(st.locked) >= configLockWait)
			switch {
			case errors.Is(err, errConfigLocked):
				// Check again when Git removes the lock, or at the next
				// interval.
				if st.locked.IsZero() {
					st.locked = time.Now()
				}
				continue
			case err == nil:
				for i := range taken {
					alert(d.configTakenAlert(&taken[i], changed[i]))
				}
				data, sum, keys = now, sha256.Sum256(now), nil
			}
		}
		st.sum, st.read, st.locked = sum, true, time.Time{}
		st.known = dangerousEntries(data)
		for _, key := range keys {
			alert(ConfigFoundAlert(d.path, name, key))
		}
	}
}

// newKeys returns the dangerous keys of a config file with a value that the
// file did not have at the last check and that the guard does not accept.
func (d *dirGuard) newKeys(name string, data []byte) []string {
	var keys []string
	for _, e := range dangerousEntries(data) {
		if !slices.Contains(d.configs[name].known, e) && !d.accepts(name, e) && !slices.Contains(keys, e.key) {
			keys = append(keys, e.key)
		}
	}
	return keys
}

// ConfigFoundAlert is the alert for a dangerous value that stays in a config
// file of a Git directory. It has the command that removes the value.
func ConfigFoundAlert(gitDir, name, key string) Alert {
	file := filepath.Join(gitDir, name)
	return Alert{
		Kind: events.AlertGitConfig,
		Message: fmt.Sprintf("The Git config %s has a new value for %s. This key can run commands on the host, or make Git write files outside "+
			"the work tree, when you next use Git in this repository. Examine the file before you use Git.", file, key),
		Details: map[string]string{"git_dir": gitDir, "file": name, "key": key, "action": "found"},
	}
}

// configTakenAlert is the alert for a value that the guard removed. changed
// tells that the guard wrote the value of the snapshot again.
func (d *dirGuard) configTakenAlert(t *TakenFile, changed bool) Alert {
	file := filepath.Join(d.path, t.File)
	msg := fmt.Sprintf("Sandpit removed the new value of %s from the Git config %s.", t.Key, file)
	action := "removed"
	if changed {
		msg = fmt.Sprintf("Sandpit restored the value of %s in the Git config %s.", t.Key, file)
		action = "restored"
	}
	return Alert{
		Kind: events.AlertGitConfig,
		Message: msg + " This key can run commands on the host, or make Git write files outside the work tree." +
			t.CopyText(),
		Details: map[string]string{"git_dir": d.path, "file": t.File, "key": t.Key, "action": action},
		Taken:   t,
	}
}

// ownWorktree tells if e is the core.worktree that Git gives a submodule:
// a path in a folder that the sandbox can write. Git sets it for each
// submodule, so it gives no alert.
func (d *dirGuard) ownWorktree(e cfgEntry) bool {
	if !d.submodule || e.key != "core.worktree" || e.value == "" {
		return false
	}
	p := e.value
	if !filepath.IsAbs(p) {
		p = filepath.Join(d.path, p)
	}
	p = filepath.Clean(p)
	for _, r := range d.roots {
		if _, ok := relIn(r, p); ok {
			return true
		}
	}
	return false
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
	top, err := scanEntry(root, hooksName, keep, keep)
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
			// With keep, each file is hashed, also when the budget for
			// the content is used up, so that an unchanged file is
			// equal to its snapshot.
			e, err := scanEntry(root, rel, keep, keep && budget > 0)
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

// scanEntry reads one entry without following a symbolic link. With hash,
// it hashes a file; with keepContent, it also keeps the content of a file
// of at most maxHookFile bytes.
func scanEntry(root *os.Root, rel string, hash, keepContent bool) (*hookEntry, error) {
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
		switch {
		case keepContent && fi.Size() <= maxHookFile:
			b, sum, err := readHook(root, rel, maxHookFile)
			if err != nil {
				return nil, err
			}
			e.content, e.sum, e.size = b, sum, int64(len(b))
		case hash:
			_, sum, err := readHook(root, rel, -1)
			if err != nil {
				return nil, err
			}
			e.sum = sum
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
			return errNoContent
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
