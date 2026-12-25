package sandbox

import (
	"bytes"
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
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The Git guard keeps its snapshot in memory. A sandbox keeps running when
// the daemon stops, so the manager also keeps the snapshot of each cold
// start in the data folder of the sandbox: the baseline. When the manager
// connects again to a sandbox that runs, it restores the hooks of the
// baseline and sends alerts for config changes before it makes a new
// guard. Else a hook that the agent wrote while no daemon ran would become
// part of the new snapshot.
//
// A stop that the guard watched to its end removes the baseline (the
// guard verified each Git directory). A baseline that is still there at a
// cold start, or at the restart of a daemon that finds the sandbox gone,
// comes from a session that no guard watched to its end: the manager first
// restores it, and guards each Git directory that the baseline does not
// have as new (only its sample hooks stay).
//
// The restore looks only at the folders that the sandbox could write in that
// session. An update can change the mounts before the restore, so the
// baseline has the mounts of its session (baselineRun).

const (
	// guardBaselineFile is the baseline file in the data folder.
	guardBaselineFile = "gitguard.json"
	// baselineVersion 2 is removed after a guarded stop. A version 1 file
	// of an older daemon stays after each stop, so a cold start does not
	// restore it.
	baselineVersion = 2
	// Limits of a baseline. They are the limits of the Git guard.
	maxBaselineEntries = 4096
	maxBaselineFile    = 1 << 20
	maxBaselineBytes   = 16 << 20
	maxBaselineAlerts  = 20
	// maxBaselineConfig limits the content that the baseline has of a config
	// file, and maxBaselineConfigs the content of all of them.
	maxBaselineConfig  = 1 << 20
	maxBaselineConfigs = 8 << 20
	// maxBaselineSize limits the baseline file that the manager reads.
	maxBaselineSize = 64 << 20
	hooksDirName    = "hooks"
	// guardEndWait is the wait for the last check of the guard of a start
	// that failed.
	guardEndWait = 500 * time.Millisecond
)

// Entry kinds of a baseline.
const (
	kindDir     = "dir"
	kindFile    = "file"
	kindSymlink = "symlink"
	kindOther   = "other"
)

type guardBaseline struct {
	Version int           `json:"version"`
	Dirs    []dirBaseline `json:"dirs"`
	// Run are the settings of the run that the baseline is for. They are
	// nil in a baseline of an older daemon (addBaselineRun).
	Run *baselineRun `json:"run,omitempty"`
	// Partial is true when a restore verified the other Git directories of
	// the run, and only those in Dirs are left. The user can have new hooks
	// in the others, so they are not new Git directories of the agent.
	Partial bool `json:"partial,omitempty"`
}

// baselineRun are the settings that tell which Git directories a sandbox
// could write during a run. The settings of the sandbox can be others at
// the restore, because an update applies when the sandbox stopped.
type baselineRun struct {
	Mounts  []backend.Mount `json:"mounts"`
	GitDirs []string        `json:"git_dirs,omitempty"`
	Shadows []string        `json:"shadows,omitempty"`
}

// dirBaseline is the baseline of one Git directory.
type dirBaseline struct {
	Path string `json:"path"`
	// Hooks are the entries of hooks/, with "hooks" first. It is empty when
	// hooks/ did not exist.
	Hooks []baselineEntry `json:"hooks,omitempty"`
	// NoHooks is true when the manager could neither read hooks/ nor move
	// it away. A restore then moves the folder away, or alerts.
	NoHooks bool             `json:"no_hooks,omitempty"`
	Configs []baselineConfig `json:"configs"`
}

type baselineEntry struct {
	// Path is relative to the Git directory: "hooks" or "hooks/pre-commit".
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Mode   uint32 `json:"mode"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// Data is the content of a file. It is empty for a file that is larger
	// than the limits; such a file cannot be restored.
	Data   []byte `json:"data,omitempty"`
	Stored bool   `json:"stored,omitempty"`
	Target string `json:"target,omitempty"`
}

type baselineConfig struct {
	Name   string `json:"name"`
	Exists bool   `json:"exists"`
	SHA256 string `json:"sha256,omitempty"`
	// Known are the values of the file that can run a program
	// (workspace.DangerousConfig), and HasKnown tells that they are there. A
	// file of an older daemon does not have them, and a file that is too large
	// for a check does not either.
	Known    []byte `json:"known,omitempty"`
	HasKnown bool   `json:"has_known,omitempty"`
	// Data is the content for a restore, when Stored is set, and Link the
	// target of a symbolic link.
	Data   []byte `json:"data,omitempty"`
	Stored bool   `json:"stored,omitempty"`
	Link   string `json:"link,omitempty"`
}

// takeConfig returns the baseline of a config file of the Git directory that is
// open as root. budget is the content that the baseline still has room for.
func takeConfig(root *os.Root, name string, budget *int) baselineConfig {
	c := baselineConfig{Name: name, HasKnown: true}
	f, ok := workspace.ReadConfigFile(root, name)
	if !ok {
		return c
	}
	c.Exists, c.SHA256, c.Link, c.HasKnown = true, f.SHA256, f.Link, !f.Large
	if f.Large {
		return c
	}
	c.Known = workspace.DangerousConfig(f.Data)
	if f.Link == "" && len(f.Data) <= min(maxBaselineConfig, *budget) {
		c.Data, c.Stored = f.Data, true
		*budget -= len(f.Data)
	}
	return c
}

// configBytes returns the size of the config files that b has the content of.
func (b *guardBaseline) configBytes() int {
	n := 0
	for _, db := range b.Dirs {
		for _, c := range db.Configs {
			n += len(c.Data)
		}
	}
	return n
}

// known returns the config files for GuardConfig.Known.
func (b *guardBaseline) known() map[string]map[string]workspace.KnownConfig {
	out := map[string]map[string]workspace.KnownConfig{}
	for _, db := range b.Dirs {
		files := map[string]workspace.KnownConfig{}
		for _, c := range db.Configs {
			if c.HasKnown {
				k := workspace.KnownConfig{Dangerous: c.Known, Link: c.Link}
				if c.Stored {
					// Not nil: the file can be empty.
					k.Content = append([]byte{}, c.Data...)
				}
				files[c.Name] = k
			}
		}
		if len(files) == len(gitConfigFiles) {
			out[db.Path] = files
		}
	}
	return out
}

// runOf returns the settings of a run of sb.
func runOf(sb *Sandbox) *baselineRun {
	return &baselineRun{Mounts: slices.Clone(sb.Mounts), GitDirs: slices.Clone(sb.GitDirs), Shadows: slices.Clone(sb.Shadows)}
}

// ofRun returns sb with the settings of the run that b is for.
func (b *guardBaseline) ofRun(sb *Sandbox) *Sandbox {
	r := b.Run
	if r == nil || slices.Equal(r.Mounts, sb.Mounts) && slices.Equal(r.GitDirs, sb.GitDirs) && slices.Equal(r.Shadows, sb.Shadows) {
		return sb
	}
	c := *sb
	c.Mounts, c.GitDirs, c.Shadows = r.Mounts, r.GitDirs, r.Shadows
	return &c
}

// fresh returns the Git directories of gs that the agent can have made
// after b, so that no guard trusts them. A baseline of version 1 has only
// Sandbox.GitDirs, so it cannot tell.
func (b *guardBaseline) fresh(gs guardSet) []string {
	if b.Version < 2 || b.Partial {
		return nil
	}
	return gs.notIn(b)
}

// addBaselineRun gives the baseline of an older daemon the settings of its
// run. recover calls it before the settings of sb can change.
func (m *manager) addBaselineRun(sb *Sandbox) {
	file := m.baselinePath(sb.ID)
	b, err := readBaseline(file)
	if err != nil || b.Run != nil {
		// The users of the baseline report an error.
		return
	}
	b.Run = runOf(sb)
	if err := writeBaseline(file, b); err != nil {
		m.log.Warn("cannot write the Git guard baseline of a sandbox", "sandbox", sb.Name, "err", err)
	}
}

func writeBaseline(file string, b *guardBaseline) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return writeFileAtomic(file, data)
}

func (m *manager) baselinePath(id string) string {
	return filepath.Join(m.paths.SandboxDataDir(id), guardBaselineFile)
}

// guardSet are the Git directories of a sandbox that the guard watches,
// and the folders where it looks for more.
type guardSet struct {
	// primary are the Git directories of the sandbox (Sandbox.GitDirs)
	// that are folders now.
	primary []string
	// found are the other Git directories in the folders that the
	// sandbox can write: submodules, linked worktrees and nested
	// repositories (workspace.FindGitDirs).
	found []string
	// roots are the folders that the sandbox can write, and skip the
	// shadow folders in them.
	roots, skip []string
	// linked are the Git directories of the sandbox that are a symbolic
	// link now. guardSet sent an alert for each one.
	linked []string
}

func (gs guardSet) all() []string { return append(slices.Clone(gs.primary), gs.found...) }

func (gs guardSet) empty() bool {
	return len(gs.primary) == 0 && len(gs.found) == 0 && len(gs.roots) == 0
}

// guardConfig returns the configuration of the Git guard of a sandbox. The Git
// directories in fresh are not trusted. known are the config files of a
// baseline, or nil.
func (m *manager) guardConfig(sb *Sandbox, gs guardSet, known map[string]map[string]workspace.KnownConfig, fresh []string) workspace.GuardConfig {
	cfg := workspace.GuardConfig{Roots: gs.roots, Skip: gs.skip, New: slices.Clone(fresh), Known: known,
		Alert: m.guardAlert(sb), Keep: m.guardKeep(sb), RevertConfig: m.settings().GuardRevertGitConfig()}
	for _, d := range gs.primary {
		if !slices.Contains(fresh, d) {
			cfg.Dirs = append(cfg.Dirs, d)
		}
	}
	for _, d := range gs.found {
		if !slices.Contains(fresh, d) {
			cfg.Found = append(cfg.Found, d)
		}
	}
	return cfg
}

// notIn returns the Git directories that the baseline does not have.
func (gs guardSet) notIn(b *guardBaseline) []string {
	var out []string
	for _, d := range gs.all() {
		if !slices.ContainsFunc(b.Dirs, func(db dirBaseline) bool { return db.Path == d }) {
			out = append(out, d)
		}
	}
	return out
}

// shadowedFolders returns the host folders under the shadow folders of a
// sandbox. They are not in the sandbox.
func shadowedFolders(sb *Sandbox) []string {
	var out []string
	for _, sh := range sb.Shadows {
		for _, mt := range sb.Mounts {
			if rel, err := filepath.Rel(mt.Destination, sh); err == nil && within(sh, mt.Destination) {
				out = append(out, filepath.Join(mt.Source, rel))
			}
		}
	}
	return out
}

// guardSet returns the Git directories of a sandbox that the guard can
// watch. A directory that became a symbolic link is left out with an
// alert: the guard would watch the folder that the link names.
func (m *manager) guardSet(sb *Sandbox) guardSet {
	var gs guardSet
	for _, d := range sb.GitDirs {
		real, err := realpath.Eval(d)
		if err != nil {
			continue
		}
		if real != d {
			m.alert(sb.Name, events.AlertGitConfig, fmt.Sprintf("The Git directory %s is now a symbolic link to %s, so Sandpit does not watch it. "+
				"Git on the host can run hooks and commands from there. Examine it before you use Git in this repository.", d, real),
				map[string]string{"sandbox": sb.Name, "git_dir": d, "change": "symlink"})
			gs.linked = append(gs.linked, d)
			continue
		}
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			// A ".git" file now: the search finds the folder that it
			// names, when the sandbox can write that folder.
			continue
		}
		gs.primary = append(gs.primary, d)
	}
	// In clone mode, the source mounts are read-only, but an extra mount
	// can be a folder that the sandbox can write.
	if sb.Mode != ModeDirect && sb.Mode != ModeClone {
		return gs
	}
	gs.roots, gs.skip = writableFolders(sb)
	found, complete := workspace.FindGitDirs(gs.primary, gs.roots, gs.skip)
	if !complete {
		m.log.Warn("the search for the Git directories of a sandbox stopped at its limit", "sandbox", sb.Name)
	}
	gs.found = found
	return gs
}

// startGuard makes the Git guard of a cold start and writes its baseline.
// A baseline of an earlier session that no guard watched to its end is
// restored first. It also writes the list of the host files (hostfiles.go).
func (m *manager) startGuard(e *entry, sb *Sandbox) *guardRun {
	file := m.baselinePath(sb.ID)
	m.clearGuardWarnings(sb.Name, true)
	gs := m.guardSet(sb)
	defer m.startHostFiles(e, gs)
	if old, err := readBaseline(file); err == nil && old.Version >= 2 {
		m.log.Warn("the last session of a sandbox did not end with a guarded stop; restoring its Git baseline", "sandbox", sb.Name)
		run, rgs := old.ofRun(sb), gs
		if run != sb {
			rgs = m.guardSet(run)
		}
		m.applyBaseline(run, old, rgs)
	}
	if gs.empty() {
		_ = os.Remove(file)
		return nil
	}
	b := takeBaseline(gs.all(), gs.roots, m.guardAlert(sb))
	b.Run = runOf(sb)
	if err := writeBaseline(file, b); err != nil {
		m.log.Warn("cannot write the Git guard baseline of a sandbox", "sandbox", sb.Name, "err", err)
		_ = os.Remove(file)
	}
	return m.newGuardFor(sb, gs, b.known(), nil)
}

// guardStartFailed ends the guard of a start that failed. When the sandbox
// surely stopped, it also removes the baselines of the start, so that the next
// start does not undo what the user changes until then.
func (m *manager) guardStartFailed(e *entry, guard *guardRun, stopped bool) {
	if guard != nil {
		guard.discard()
	}
	if !stopped {
		return
	}
	if guard != nil {
		select {
		case <-guard.done:
			m.consumeBaseline(e.sb.ID, &runtime{guard: guard})
		case <-time.After(guardEndWait):
		}
	}
	m.endHostFiles(e)
}

// reconnectGuard makes the Git guard of a sandbox that runs. It first
// restores the hooks of the baseline and sends alerts for config files
// that changed since the baseline. A Git directory that the baseline does
// not have is guarded as new.
func (m *manager) reconnectGuard(sb *Sandbox) *guardRun {
	m.clearGuardWarnings(sb.Name, false)
	gs := m.guardSet(sb)
	if gs.empty() {
		return nil
	}
	b, err := readBaseline(m.baselinePath(sb.ID))
	if err != nil {
		m.log.Warn("the Git guard has no baseline for a sandbox that runs; it takes a new snapshot", "sandbox", sb.Name, "err", err)
		return m.newGuardFor(sb, gs, nil, nil)
	}
	m.restoreBaseline(sb, b, gs)
	return m.newGuardFor(sb, gs, b.known(), b.fresh(gs))
}

// applyBaseline restores a baseline of a sandbox that no guard watches,
// and checks once each Git directory that the baseline does not have as
// new. sb has the settings of the run of b (guardBaseline.ofRun), and gs is
// its guard set. applyBaseline returns the part of b that a later restore
// must do again: nil when it verified each Git directory.
func (m *manager) applyBaseline(sb *Sandbox, b *guardBaseline, gs guardSet) *guardBaseline {
	left := m.restoreBaseline(sb, b, gs)
	switch {
	case !workspace.NewGuard(m.guardConfig(sb, gs, b.known(), b.fresh(gs))).CheckOnce():
		return b
	case len(left) == 0:
		return nil
	}
	return &guardBaseline{Version: b.Version, Dirs: left, Run: b.Run, Partial: true}
}

// restoreAfterOutage restores the Git baseline of a sandbox that stopped
// while no daemon ran, so that a hook that the agent wrote then does not
// stay. It removes the baseline when it verified each Git directory, and
// else keeps the part that it could not verify for the next start. sb has
// the settings of the run that ended.
func (m *manager) restoreAfterOutage(sb *Sandbox) {
	file := m.baselinePath(sb.ID)
	b, err := readBaseline(file)
	if errors.Is(err, fs.ErrNotExist) {
		if len(sb.GitDirs) > 0 {
			m.alert(sb.Name, events.AlertGitConfig, fmt.Sprintf("Sandbox %s stopped while the daemon was not running, and Sandpit has no snapshot of its Git directories, "+
				"so it cannot restore them. Examine the Git hooks and config in %s before you use Git there.", sb.Name, strings.Join(sb.GitDirs, ", ")),
				map[string]string{"sandbox": sb.Name, "change": "unverified"})
		}
		return
	}
	if err != nil {
		m.log.Warn("cannot read the Git guard baseline of a sandbox", "sandbox", sb.Name, "err", err)
		m.alert(sb.Name, events.AlertGitConfig, fmt.Sprintf("Sandbox %s stopped while the daemon was not running, and Sandpit cannot read the snapshot of its Git directories. "+
			"Examine the Git hooks and config in %s before you use Git there.", sb.Name, strings.Join(sb.GitDirs, ", ")),
			map[string]string{"sandbox": sb.Name, "change": "unverified"})
		return
	}
	m.clearGuardWarnings(sb.Name, false)
	sb = b.ofRun(sb)
	switch left := m.applyBaseline(sb, b, m.guardSet(sb)); left {
	case nil:
		_ = os.Remove(file)
	case b:
	default:
		if err := writeBaseline(file, left); err != nil {
			m.log.Warn("cannot write the Git guard baseline of a sandbox", "sandbox", sb.Name, "err", err)
		}
	}
}

// consumeBaseline removes the baseline after a stop that the Git guard of
// rt watched to its end and in which it verified each Git directory. The
// next cold start then trusts the Git directories as they are.
func (m *manager) consumeBaseline(id string, rt *runtime) {
	if rt == nil || rt.guard == nil || !rt.guard.g.Verified() {
		return
	}
	m.mu.Lock()
	e := m.byID[id]
	failed := e != nil && slices.ContainsFunc(e.sb.Warnings, isGuardWarning)
	m.mu.Unlock()
	if failed {
		return
	}
	_ = os.Remove(m.baselinePath(id))
}

// guardFailedPrefix starts the warning of a sandbox whose Git guard could
// not verify a Git directory.
const guardFailedPrefix = "Sandpit could not verify or restore the Git hooks"

func guardFailedWarning(gitDir string) string {
	return fmt.Sprintf("%s or config in %s. Do not run Git in this repository until you examine it.", guardFailedPrefix, gitDir)
}

// markGuardFailed adds a warning to a sandbox whose Git guard could not
// verify a Git directory, so that inspect and the state after a stop show
// it.
func (m *manager) markGuardFailed(name, gitDir string) {
	m.mu.Lock()
	e := m.byName[name]
	m.mu.Unlock()
	if e == nil {
		return
	}
	w := guardFailedWarning(gitDir)
	m.update(e, func(s *Sandbox) {
		if !slices.Contains(s.Warnings, w) {
			s.Warnings = append(s.Warnings, w)
		}
	})
}

// clearGuardWarnings removes the warnings of markGuardFailed before a new
// guard checks the Git directories again. With notes, it also removes the
// warnings of noteUnkept.
func (m *manager) clearGuardWarnings(name string, notes bool) {
	old := func(w string) bool { return isGuardWarning(w) || notes && isGuardNote(w) }
	m.mu.Lock()
	e := m.byName[name]
	has := e != nil && slices.ContainsFunc(e.sb.Warnings, old)
	if has && notes {
		e.guardNotes = nil
	}
	m.mu.Unlock()
	if has {
		m.update(e, func(s *Sandbox) { s.Warnings = slices.DeleteFunc(slices.Clone(s.Warnings), old) })
	}
}

func isGuardWarning(w string) bool { return strings.HasPrefix(w, guardFailedPrefix) }

// guardFailure returns the first warning of markGuardFailed, or "".
func guardFailure(sb *Sandbox) string {
	for _, w := range sb.Warnings {
		if isGuardWarning(w) {
			return w
		}
	}
	return ""
}

func readBaseline(file string) (*guardBaseline, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBaselineSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBaselineSize {
		return nil, errors.New("the baseline file is too large")
	}
	var b guardBaseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("bad baseline file: %w", err)
	}
	if b.Version != 1 && b.Version != baselineVersion {
		return nil, fmt.Errorf("baseline version %d is not supported", b.Version)
	}
	return &b, nil
}

// takeBaseline reads the hooks and the config files of each Git directory.
// When it cannot read a hooks folder, it moves the folder away, so that
// Git on the host does not use it, and the baseline has no hooks folder.
func takeBaseline(dirs, roots []string, alert func(workspace.Alert)) *guardBaseline {
	b := &guardBaseline{Version: baselineVersion, Dirs: []dirBaseline{}}
	budget := maxBaselineConfigs
	for _, d := range dirs {
		root, err := workspace.OpenGitDir(d, roots)
		if err != nil {
			// The guard sends an alert for a Git directory that it
			// cannot open.
			continue
		}
		db := dirBaseline{Path: d, Configs: []baselineConfig{}}
		tree, err := scanTree(root, true)
		if err != nil {
			if moved, merr := workspace.MoveHooksAside(root); merr == nil {
				alert(workspace.HooksMovedAlert(d, moved, err))
				tree, err = nil, nil
			} else {
				alert(workspace.HooksFailedAlert(d, errors.Join(err, merr)))
			}
		}
		if err == nil {
			db.Hooks = tree
		} else {
			db.NoHooks = true
		}
		for _, name := range gitConfigFiles {
			db.Configs = append(db.Configs, takeConfig(root, name, &budget))
		}
		root.Close()
		b.Dirs = append(b.Dirs, db)
	}
	return b
}

// scanTree reads hooks/ without following symbolic links, parents first.
// With keep, it keeps the content of each file within the limits.
func scanTree(root *os.Root, keep bool) ([]baselineEntry, error) {
	top, err := scanOne(root, hooksDirName, keep)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := []baselineEntry{*top}
	if top.Kind != kindDir {
		return out, nil
	}
	budget := int64(maxBaselineBytes)
	var walk func(dir string) error
	walk = func(dir string) error {
		f, err := root.Open(dir)
		if err != nil {
			return err
		}
		names, err := f.Readdirnames(maxBaselineEntries + 1)
		f.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		sort.Strings(names)
		for _, n := range names {
			if len(out) > maxBaselineEntries {
				return errors.New("too many files")
			}
			rel := path.Join(dir, n)
			e, err := scanOne(root, rel, keep && budget > 0)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if e.Stored {
				budget -= int64(len(e.Data))
				if budget < 0 {
					e.Data, e.Stored = nil, false
				}
			}
			out = append(out, *e)
			if e.Kind == kindDir {
				if err := walk(rel); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(hooksDirName); err != nil {
		return nil, err
	}
	return out, nil
}

// scanOne reads one entry. It always hashes a file.
func scanOne(root *os.Root, rel string, keep bool) (*baselineEntry, error) {
	fi, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	e := &baselineEntry{Path: rel, Mode: uint32(fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky))}
	switch {
	case fi.IsDir():
		e.Kind = kindDir
	case fi.Mode()&fs.ModeSymlink != 0:
		e.Kind = kindSymlink
		if e.Target, err = root.Readlink(rel); err != nil {
			return nil, err
		}
	case fi.Mode().IsRegular():
		e.Kind = kindFile
		limit := int64(-1)
		if keep && fi.Size() <= maxBaselineFile {
			limit = maxBaselineFile
		}
		data, sum, size, err := readRootFile(root, rel, limit)
		if err != nil {
			return nil, err
		}
		e.SHA256, e.Size = sum, size
		if data != nil {
			e.Data, e.Stored = data, true
		}
	default:
		e.Kind = kindOther
	}
	return e, nil
}

// readRootFile reads a regular file in root and never follows a symbolic
// link. limit < 0 only hashes the file.
func readRootFile(root *os.Root, rel string, limit int64) (data []byte, sum string, size int64, err error) {
	lfi, err := root.Lstat(rel)
	if err != nil {
		return nil, "", 0, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, "", 0, errors.New("not a regular file")
	}
	f, err := workspace.OpenRootFile(root, rel)
	if err != nil {
		return nil, "", 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(lfi, st) {
		return nil, "", 0, errors.New("the file changed while it was read")
	}
	h := sha256.New()
	var r io.Reader = f
	var buf bytes.Buffer
	if limit >= 0 {
		r = io.TeeReader(io.LimitReader(f, limit+1), &buf)
	}
	n, err := io.Copy(h, r)
	if err != nil {
		return nil, "", 0, err
	}
	if limit >= 0 {
		if n > limit {
			return nil, "", 0, errors.New("the file grew while it was read")
		}
		data = buf.Bytes()
		if data == nil {
			data = []byte{}
		}
	}
	return data, hex.EncodeToString(h.Sum(nil)), n, nil
}

// restoreBaseline restores the hooks of the baseline in each of its Git
// directories, and sends an alert for each config file that changed when no
// guard compares its values. For the Git directories of gs that the baseline
// has the values of, the guard that the caller makes next finds the new values
// (guardBaseline.known). sb has the settings of the run of the baseline, and gs
// is its guard set. restoreBaseline opens a Git directory in a root of gs
// through that root. A Git directory of the baseline can be missing in gs, for
// example because the search stopped at its limit: restoreBaseline restores it
// too. It returns the Git directories whose hooks folder it could not verify,
// and sends an alert for each one.
func (m *manager) restoreBaseline(sb *Sandbox, b *guardBaseline, gs guardSet) []dirBaseline {
	alert, keep := m.guardAlert(sb), m.guardKeep(sb)
	known, watched := b.known(), gs.all()
	var left []dirBaseline
	for _, db := range b.Dirs {
		root, there, err := openBaselineDir(db.Path, gs, sb.Mounts, alert)
		if err != nil {
			alert(workspace.HooksFailedAlert(db.Path, err))
			left = append(left, db)
			continue
		}
		if !there {
			continue
		}
		if !restoreHooks(root, db, alert, keep) {
			left = append(left, db)
		}
		checkBaselineConfigs(root, db, known[db.Path] != nil && slices.Contains(watched, db.Path), alert)
		root.Close()
	}
	return left
}

// openBaselineDir opens the Git directory dir of a baseline. It returns an
// error when it cannot tell what dir has now. there is false when dir is not
// a folder any more, so that it has no hooks. openBaselineDir then sends an
// alert when something else is at the path.
func openBaselineDir(dir string, gs guardSet, mounts []backend.Mount, alert func(workspace.Alert)) (root *os.Root, there bool, err error) {
	if slices.Contains(gs.linked, dir) {
		return nil, false, nil
	}
	known := slices.Contains(gs.all(), dir)
	fi, err := os.Lstat(dir)
	if err == nil && fi.IsDir() {
		// The guard set has only real paths.
		real := dir
		if !known {
			real, err = realpath.Eval(dir)
		}
		if err == nil && real == dir {
			root, err = workspace.OpenGitDir(dir, gs.roots)
			return root, err == nil, err
		}
	}
	if errors.Is(err, fs.ErrNotExist) && !known {
		if sourceMissing(dir, mounts) {
			// For example a disk that is not connected. The folder can
			// come back with the hooks of the agent.
			return nil, false, errors.New("the shared folder of the repository is not there")
		}
		// The agent or the user removed the repository.
		return nil, false, nil
	}
	alert(workspace.Alert{
		Kind: events.AlertGitConfig,
		Message: fmt.Sprintf("The Git directory %s was removed or replaced while the daemon was not running. Git on the host can run "+
			"hooks and commands from a new directory there. Examine it before you use Git in this repository.", dir),
		Details: map[string]string{"git_dir": dir, "change": "replaced"},
	})
	return nil, false, nil
}

// sourceMissing tells if a folder that the sandbox could write and that has
// p is not on the host.
func sourceMissing(p string, mounts []backend.Mount) bool {
	return slices.ContainsFunc(mounts, func(mt backend.Mount) bool {
		if mt.ReadOnly || !within(p, mt.Source) {
			return false
		}
		_, err := os.Stat(mt.Source)
		return err != nil
	})
}

func depthOf(rel string) int { return strings.Count(rel, "/") }

// keepFile is GuardConfig.Keep.
type keepFile = func(*workspace.TakenFile) error

// restoreHooks makes hooks/ the same as the baseline: it takes each entry
// that the baseline does not have away and writes again each entry that
// changed. keep gets a copy of what it takes away. All writes go through root.
// When it cannot read the folder, or cannot remove or write an entry, it moves
// the folder away and makes it again from the baseline. It tells if the folder
// is verified: false after a "failed" alert.
func restoreHooks(root *os.Root, db dirBaseline, alert func(workspace.Alert), keep keepFile) bool {
	if db.NoHooks {
		// The baseline could not record the folder: move it away.
		moved, err := workspace.MoveHooksAside(root)
		switch {
		case err == nil:
			alert(workspace.HooksMovedAlert(db.Path, moved, errors.New("the snapshot has no record of the folder")))
		case errors.Is(err, fs.ErrNotExist):
		default:
			alert(workspace.HooksFailedAlert(db.Path, err))
			return false
		}
		return true
	}
	alerts, more := 0, map[string]int{}
	send := func(rel, action string, t *workspace.TakenFile) {
		alerts++
		if alerts > maxBaselineAlerts {
			more[action]++
			return
		}
		alert(workspace.Alert{
			Kind:    events.AlertGitHookRestored,
			Message: workspace.HookMessage(db.Path, rel, action, true, t),
			Details: map[string]string{"git_dir": db.Path, "file": strings.TrimPrefix(rel, hooksDirName+"/"), "action": action},
			Taken:   t,
		})
	}
	defer func() {
		if len(more) > 0 {
			alert(workspace.MoreHooksAlert(db.Path, more))
		}
	}()

	fix := func(cur []baselineEntry) error { return fixBaselineHooks(root, db, cur, send, keep) }
	var err error
	// A program of the sandbox can add a file at the same time, so an error can
	// go away with a new scan.
	for range 3 {
		var cur []baselineEntry
		if cur, err = scanTree(root, false); err != nil {
			break
		}
		if err = fix(cur); err == nil {
			return true
		}
	}
	// Move the folder away, and make it again.
	moved, merr := workspace.MoveHooksAside(root)
	if merr != nil && !errors.Is(merr, fs.ErrNotExist) {
		alert(workspace.HooksFailedAlert(db.Path, errors.Join(err, merr)))
		return false
	}
	if rerr := fix(nil); rerr != nil {
		alert(workspace.HooksFailedAlert(db.Path, errors.Join(err, rerr)))
		return false
	}
	if moved != "" {
		alert(workspace.HooksMovedAlert(db.Path, moved, err))
	}
	return true
}

// fixBaselineHooks takes the entries of cur that the baseline does not
// have away, deepest paths first, and makes each entry of the baseline that
// changed or is missing, parents first. It returns an error when it cannot
// remove or write an entry. A file whose content the baseline does not
// have is reported as "lost".
func fixBaselineHooks(root *os.Root, db dirBaseline, cur []baselineEntry, send func(rel, action string, t *workspace.TakenFile), keep keepFile) error {
	base := map[string]*baselineEntry{}
	for i := range db.Hooks {
		base[db.Hooks[i].Path] = &db.Hooks[i]
	}
	var extra []baselineEntry
	for _, c := range cur {
		if base[c.Path] == nil {
			extra = append(extra, c)
		}
	}
	sort.Slice(extra, func(i, j int) bool {
		di, dj := depthOf(extra[i].Path), depthOf(extra[j].Path)
		return di > dj || di == dj && extra[i].Path < extra[j].Path
	})
	// ok is false when the entry is gone: its writer, or the guard of another
	// sandbox, removed it.
	take := func(rel, action string) (t *workspace.TakenFile, ok bool, err error) {
		t, err = workspace.TakeHook(root, db.Path, rel, action, keep)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, false, nil
		case err != nil:
			return nil, false, fmt.Errorf("remove %s: %w", rel, err)
		}
		return t, true, nil
	}
	for _, c := range extra {
		t, ok, err := take(c.Path, GuardRemoved)
		if err != nil {
			return err
		}
		if ok && (c.Kind != kindDir || c.Path == hooksDirName) {
			send(c.Path, GuardRemoved, t)
		}
	}
	// db.Hooks has parents first.
	for i := range db.Hooks {
		want := &db.Hooks[i]
		now, err := scanOne(root, want.Path, false)
		if err == nil && sameEntry(now, want) {
			continue
		}
		if err == nil && now.Kind == kindDir && want.Kind == kindDir {
			if err := root.Chmod(want.Path, fs.FileMode(want.Mode)); err != nil {
				return fmt.Errorf("chmod %s: %w", want.Path, err)
			}
			continue
		}
		action := GuardRestored
		if want.Kind == kindFile && !want.Stored && want.Size > 0 {
			action = GuardLost
		}
		var taken *workspace.TakenFile
		switch {
		case err == nil && now.Kind == kindFile && want.Kind == kindFile && now.SHA256 == want.SHA256 && now.Size == want.Size && want.Stored:
			// Only the mode changed: the baseline is the copy.
			if err := root.Remove(want.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove %s: %w", want.Path, err)
			}
		case err == nil:
			if taken, _, err = take(want.Path, action); err != nil {
				return err
			}
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		if err := makeEntry(root, want); err != nil {
			if errors.Is(err, errNoBaselineContent) {
				send(want.Path, action, taken)
				continue
			}
			return fmt.Errorf("restore %s: %w", want.Path, err)
		}
		if want.Kind != kindDir || want.Path == hooksDirName {
			send(want.Path, action, taken)
		}
	}
	return nil
}

// errNoBaselineContent is the error of a restore of a file whose content
// the baseline does not have.
var errNoBaselineContent = errors.New("the baseline has no content for the file")

func sameEntry(now, want *baselineEntry) bool {
	if now.Kind != want.Kind || now.Mode != want.Mode {
		return false
	}
	switch now.Kind {
	case kindFile:
		return now.Size == want.Size && now.SHA256 == want.SHA256
	case kindSymlink:
		return now.Target == want.Target
	}
	return true
}

// makeEntry makes an entry of the baseline. The path must not exist.
func makeEntry(root *os.Root, e *baselineEntry) error {
	switch e.Kind {
	case kindDir:
		if err := root.Mkdir(e.Path, 0o700); err != nil {
			return err
		}
	case kindSymlink:
		return root.Symlink(e.Target, e.Path)
	case kindFile:
		if !e.Stored && e.Size > 0 {
			return errNoBaselineContent
		}
		f, err := root.OpenFile(e.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.Write(e.Data); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	default:
		return errors.New("cannot restore this file type")
	}
	return root.Chmod(e.Path, fs.FileMode(e.Mode))
}

// checkBaselineConfigs sends an alert for each config file that changed
// since the baseline and has keys that can run commands or move the work
// tree. It does not change the files. The alert names the keys, never their
// values. With known, the guard compares the values that the baseline has.
func checkBaselineConfigs(root *os.Root, db dirBaseline, known bool, alert func(workspace.Alert)) {
	if known {
		return
	}
	for _, b := range db.Configs {
		c, ok := workspace.ReadConfigFile(root, b.Name)
		if !ok || b.Exists && c.SHA256 == b.SHA256 {
			continue
		}
		file := filepath.Join(db.Path, b.Name)
		switch keys := workspace.DangerousKeys(c.Data); {
		case c.Link != "":
			alert(workspace.Alert{
				Kind: events.AlertGitConfig,
				Message: fmt.Sprintf("The Git config %s changed into a symbolic link while the daemon was not running. Git on the host reads the file that it points to. "+
					"Examine it before you use Git in this repository.", file),
				Details: map[string]string{"git_dir": db.Path, "file": b.Name, "change": "symlink"},
			})
		case c.Large:
			// The guard sends the alert for a file that it cannot check.
		case len(keys) > 0:
			alert(workspace.Alert{
				Kind: events.AlertGitConfig,
				Message: fmt.Sprintf("The Git config %s changed while the daemon was not running, and it has keys that can run commands on the host, or make Git write files outside the work tree, when you next use Git: %s. "+
					"Examine the file before you use Git in this repository.", file, cleanText(strings.Join(keys, ", "), maxErrText)),
				Details: map[string]string{"git_dir": db.Path, "file": b.Name, "keys": cleanText(strings.Join(keys, ","), maxErrText)},
			})
		}
	}
}

// configSnap is the state of a config file of a Git directory before or
// after a change that the daemon makes.
type configSnap struct {
	ok  bool
	sum string
	// keys are the dangerous keys of the file, joined with commas, or
	// "symlink" for a symbolic link, or "large" for a file that the guard
	// cannot check.
	keys string
}

// snapshotConfigs reads the config files of the Git directory dir.
func snapshotConfigs(dir string) map[string]configSnap {
	out := map[string]configSnap{}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return out
	}
	defer root.Close()
	for _, name := range gitConfigFiles {
		c, ok := workspace.ReadConfigFile(root, name)
		s := configSnap{ok: ok, sum: c.SHA256}
		switch {
		case c.Link != "":
			s.keys = kindSymlink
		case c.Large:
			s.keys = "large"
		case ok:
			s.keys = strings.Join(workspace.DangerousKeys(c.Data), ",")
		}
		out[name] = s
	}
	return out
}

// retakeConfigBaselines takes again the config sums of the Git directory
// dir in the baselines of the running sandboxes, after the daemon changed
// a config file of dir (before is the state before the change). Else the
// manager would send an alert for that change when it connects again to
// such a sandbox after a restart. A sum changes only when the baseline has
// the sum of before, and when the change added or removed no dangerous
// key: a change of the agent that the guard did not see yet stays visible.
//
// The manager does this only for a sandbox whose operation lock is free.
// A sandbox that starts or stops at the same time keeps its baseline.
func (m *manager) retakeConfigBaselines(dir string, before map[string]configSnap) {
	after := snapshotConfigs(dir)
	changed := map[string]configSnap{}
	for name, a := range after {
		if b := before[name]; a != b && a.keys == b.keys {
			changed[name] = a
		}
	}
	if len(changed) == 0 {
		return
	}
	m.mu.Lock()
	var entries []*entry
	for _, e := range m.byID {
		if e.rt != nil && e.rt.guard != nil && !e.gone {
			entries = append(entries, e)
		}
	}
	m.mu.Unlock()
	for _, e := range entries {
		select {
		case e.lock <- struct{}{}:
		default:
			continue
		}
		m.retakeBaseline(e, dir, before, changed)
		unlockEntry(e)
	}
}

// retakeBaseline changes the config sums of dir in the baseline of one
// sandbox. The caller holds the operation lock of e.
func (m *manager) retakeBaseline(e *entry, dir string, before, changed map[string]configSnap) {
	m.mu.Lock()
	id, name, running := e.sb.ID, e.sb.Name, e.rt != nil && e.rt.guard != nil
	m.mu.Unlock()
	if !running {
		return
	}
	m.baselineMu.Lock()
	defer m.baselineMu.Unlock()
	file := m.baselinePath(id)
	b, err := readBaseline(file)
	if err != nil {
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		root = nil
	} else {
		defer root.Close()
	}
	edited := false
	for i := range b.Dirs {
		db := &b.Dirs[i]
		if db.Path != dir {
			continue
		}
		for j := range db.Configs {
			c := &db.Configs[j]
			a, ok := changed[c.Name]
			if !ok {
				continue
			}
			if bs := before[c.Name]; c.Exists != bs.ok || c.SHA256 != bs.sum {
				continue
			}
			c.Exists, c.SHA256 = a.ok, a.sum
			if !a.ok {
				c.SHA256 = ""
			}
			if root != nil && c.Stored {
				// The content for a restore. The agent can write the file at the
				// same time, so the new content must have the known values.
				room := len(c.Data) + maxBaselineConfigs - b.configBytes()
				if now := takeConfig(root, c.Name, &room); now.SHA256 == a.sum && now.Stored && bytes.Equal(now.Known, c.Known) {
					c.Data = now.Data
				}
			}
			edited = true
		}
	}
	if !edited {
		return
	}
	if err := writeBaseline(file, b); err != nil {
		m.log.Warn("cannot write the Git guard baseline of a sandbox", "sandbox", name, "err", err)
		return
	}
	m.log.Debug("took the Git config sums again after a change of the daemon", "sandbox", name, "git_dir", dir)
}

// trustBaseline puts a hook or config values that the user wants back into the
// baseline of a sandbox, so that a restore after an outage of the daemon keeps
// them. guarded tells that the guard of the sandbox watches the Git directory.
func (m *manager) trustBaseline(sb *Sandbox, t workspace.TakenFile, guarded bool) {
	m.baselineMu.Lock()
	defer m.baselineMu.Unlock()
	file := m.baselinePath(sb.ID)
	b, err := readBaseline(file)
	if err != nil {
		return
	}
	i := slices.IndexFunc(b.Dirs, func(db dirBaseline) bool { return db.Path == t.GitDir })
	if i < 0 {
		if !guarded {
			return
		}
		// A Git directory that the guard found later. Without a baseline, a
		// new guard would only keep its sample hooks.
		db := dirBaseline{Path: t.GitDir}
		for _, name := range gitConfigFiles {
			db.Configs = append(db.Configs, baselineConfig{Name: name, HasKnown: true})
		}
		b.Dirs = append(b.Dirs, db)
		i = len(b.Dirs) - 1
	}
	db := &b.Dirs[i]
	if t.Key != "" {
		for j := range db.Configs {
			if c := &db.Configs[j]; c.Name == t.File && c.HasKnown {
				c.Known = append(c.Known, t.Content...)
			}
		}
	} else {
		db.trustHook(t)
	}
	if err := writeBaseline(file, b); err != nil {
		m.log.Warn("cannot write the Git guard baseline of a sandbox", "sandbox", sb.Name, "err", err)
	}
}

// trustHook puts a hook and its parent folders into the baseline, parents
// first.
func (db *dirBaseline) trustHook(t workspace.TakenFile) {
	e := baselineEntry{Path: t.File, Kind: kindFile, Mode: uint32(t.Mode.Perm()), Size: int64(len(t.Content)), Data: t.Content, Stored: true}
	s := sha256.Sum256(t.Content)
	e.SHA256 = hex.EncodeToString(s[:])
	if t.Mode&fs.ModeSymlink != 0 {
		// The mode of a link is not the same on each system.
		e = baselineEntry{Path: t.File, Kind: kindSymlink, Mode: 0o777, Target: t.Target}
		if fi, err := os.Lstat(filepath.Join(t.GitDir, filepath.FromSlash(t.File))); err == nil {
			e.Mode = uint32(fi.Mode().Perm())
		}
	}
	var parents []string
	for d := path.Dir(t.File); d != "."; d = path.Dir(d) {
		parents = append([]string{d}, parents...)
	}
	for _, d := range parents {
		if !slices.ContainsFunc(db.Hooks, func(x baselineEntry) bool { return x.Path == d }) {
			db.Hooks = append(db.Hooks, baselineEntry{Path: d, Kind: kindDir, Mode: 0o755})
		}
	}
	db.Hooks = slices.DeleteFunc(db.Hooks, func(x baselineEntry) bool { return x.Path == t.File })
	db.Hooks = append(db.Hooks, e)
	db.NoHooks = false
}
