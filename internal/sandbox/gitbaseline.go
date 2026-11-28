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

	"github.com/itbm/sandpit/internal/events"
	"github.com/itbm/sandpit/internal/workspace"
)

// The Git guard keeps its snapshot in memory. A sandbox keeps running when
// the daemon stops, so the manager also keeps the snapshot of each cold
// start in the data folder of the sandbox: the baseline. When the manager
// connects again to a sandbox that runs, it restores the hooks of the
// baseline and sends alerts for config changes before it makes a new
// guard. Else a hook that the agent wrote while no daemon ran would become
// part of the new snapshot.

const (
	// guardBaselineFile is the baseline file in the data folder.
	guardBaselineFile = "gitguard.json"
	baselineVersion   = 1
	// Limits of a baseline. They are the limits of the Git guard.
	maxBaselineEntries = 4096
	maxBaselineFile    = 1 << 20
	maxBaselineBytes   = 16 << 20
	maxBaselineAlerts  = 20
	// maxBaselineSize limits the baseline file that the manager reads.
	maxBaselineSize = 64 << 20
	hooksDirName    = "hooks"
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
}

// dirBaseline is the baseline of one Git directory.
type dirBaseline struct {
	Path string `json:"path"`
	// Hooks are the entries of hooks/, with "hooks" first. It is empty when
	// hooks/ did not exist.
	Hooks []baselineEntry `json:"hooks,omitempty"`
	// NoHooks is true when the manager could not read hooks/ (for example
	// too many files). The manager then does not restore hooks/.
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
}

func (m *manager) baselinePath(id string) string {
	return filepath.Join(m.paths.SandboxDataDir(id), guardBaselineFile)
}

// guardDirs returns the Git directories of a sandbox that the guard can
// watch. A directory that became a symbolic link is left out with an
// alert: the guard would watch the folder that the link names.
func (m *manager) guardDirs(sb *Sandbox) []string {
	var out []string
	for _, d := range sb.GitDirs {
		real, err := filepath.EvalSymlinks(d)
		if err != nil {
			continue
		}
		if real != d {
			m.alert(sb.Name, events.AlertGitConfig, fmt.Sprintf("The Git directory %s is now a symbolic link to %s, so Sandpit does not watch it. "+
				"Git on the host can run hooks and commands from there. Examine it before you use Git in this repository.", d, real),
				map[string]string{"sandbox": sb.Name, "git_dir": d, "change": "symlink"})
			continue
		}
		out = append(out, d)
	}
	return out
}

// startGuard makes the Git guard of a cold start and writes its baseline.
func (m *manager) startGuard(sb *Sandbox) *guardRun {
	file := m.baselinePath(sb.ID)
	dirs := m.guardDirs(sb)
	if len(dirs) == 0 {
		_ = os.Remove(file)
		return nil
	}
	b := takeBaseline(dirs)
	data, err := json.Marshal(b)
	if err == nil {
		err = writeFileAtomic(file, data)
	}
	if err != nil {
		m.log.Warn("cannot write the Git guard baseline of a sandbox", "sandbox", sb.Name, "err", err)
		_ = os.Remove(file)
	}
	return m.newGuardFor(sb, dirs)
}

// reconnectGuard makes the Git guard of a sandbox that runs. It first
// restores the hooks of the baseline and sends alerts for config files
// that changed since the baseline.
func (m *manager) reconnectGuard(sb *Sandbox) *guardRun {
	dirs := m.guardDirs(sb)
	if len(dirs) == 0 {
		return nil
	}
	b, err := readBaseline(m.baselinePath(sb.ID))
	if err != nil {
		m.log.Warn("the Git guard has no baseline for a sandbox that runs; it takes a new snapshot", "sandbox", sb.Name, "err", err)
	} else {
		restoreBaseline(b, dirs, m.guardAlert(sb.Name))
	}
	return m.newGuardFor(sb, dirs)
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
	if b.Version != baselineVersion {
		return nil, fmt.Errorf("baseline version %d is not supported", b.Version)
	}
	return &b, nil
}

// takeBaseline reads the hooks and the config files of each Git directory.
func takeBaseline(dirs []string) *guardBaseline {
	b := &guardBaseline{Version: baselineVersion, Dirs: []dirBaseline{}}
	for _, d := range dirs {
		root, err := os.OpenRoot(d)
		if err != nil {
			continue
		}
		db := dirBaseline{Path: d, Configs: []baselineConfig{}}
		tree, err := scanTree(root, true)
		if err == nil {
			db.Hooks = tree
		} else {
			db.NoHooks = true
		}
		for _, name := range gitConfigFiles {
			c := baselineConfig{Name: name}
			if sum, _, ok := configSum(root, name); ok {
				c.Exists, c.SHA256 = true, sum
			}
			db.Configs = append(db.Configs, c)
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
	f, err := root.Open(rel)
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

// configSum hashes a config file in root. A symbolic link is hashed by its
// target. data is the content of a regular file.
func configSum(root *os.Root, name string) (sum string, data []byte, ok bool) {
	fi, err := root.Lstat(name)
	if err != nil {
		return "", nil, false
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		target, _ := root.Readlink(name)
		s := sha256.Sum256([]byte("symlink\x00" + target))
		return hex.EncodeToString(s[:]), nil, true
	}
	if !fi.Mode().IsRegular() {
		return "", nil, false
	}
	f, err := root.Open(name)
	if err != nil {
		return "", nil, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !os.SameFile(fi, st) {
		return "", nil, false
	}
	// Hash the whole file, so that a large file cannot hide a change. Git
	// keys come from the first maxGitConfigFile bytes, as in the guard.
	h := sha256.New()
	var buf bytes.Buffer
	if _, err := io.Copy(h, io.TeeReader(f, &limitedBuffer{b: &buf, n: maxGitConfigFile})); err != nil {
		return "", nil, false
	}
	data = buf.Bytes()
	if data == nil {
		data = []byte{}
	}
	return hex.EncodeToString(h.Sum(nil)), data, true
}

// limitedBuffer keeps the first n bytes that it gets.
type limitedBuffer struct {
	b *bytes.Buffer
	n int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.n - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// restoreBaseline restores the hooks of the baseline in each Git directory
// of dirs, and sends an alert for each config file that changed.
func restoreBaseline(b *guardBaseline, dirs []string, alert func(workspace.Alert)) {
	for _, db := range b.Dirs {
		if !slices.Contains(dirs, db.Path) {
			continue
		}
		fi, err := os.Lstat(db.Path)
		if err != nil || !fi.IsDir() {
			alert(workspace.Alert{
				Kind: events.AlertGitConfig,
				Message: fmt.Sprintf("The Git directory %s was removed or replaced while the daemon was not running. Git on the host can run "+
					"hooks and commands from a new directory there. Examine it before you use Git in this repository.", db.Path),
				Details: map[string]string{"git_dir": db.Path, "change": "replaced"},
			})
			continue
		}
		root, err := os.OpenRoot(db.Path)
		if err != nil {
			continue
		}
		if !db.NoHooks {
			restoreHooks(root, db, alert)
		}
		checkBaselineConfigs(root, db, alert)
		root.Close()
	}
}

func depthOf(rel string) int { return strings.Count(rel, "/") }

// restoreHooks makes hooks/ the same as the baseline: it removes each entry
// that the baseline does not have and writes again each entry that
// changed. All writes go through root.
func restoreHooks(root *os.Root, db dirBaseline, alert func(workspace.Alert)) {
	hooksDir := filepath.Join(db.Path, hooksDirName)
	alerts := 0
	send := func(rel, action string) {
		alerts++
		if alerts > maxBaselineAlerts {
			return
		}
		name := strings.TrimPrefix(rel, hooksDirName+"/")
		var msg string
		switch {
		case rel == hooksDirName && action == "removed":
			msg = fmt.Sprintf("Sandpit removed the Git hooks folder %s, which was added while the daemon was not running.", hooksDir)
		case rel == hooksDirName:
			msg = fmt.Sprintf("Sandpit restored the Git hooks folder %s, which changed while the daemon was not running.", hooksDir)
		case action == "removed":
			msg = fmt.Sprintf("Sandpit removed the Git hook %q, which was added to %s while the daemon was not running.", name, hooksDir)
		case action == "lost":
			msg = fmt.Sprintf("Sandpit removed the changed Git hook %q in %s, but could not restore the original.", name, hooksDir)
		default:
			msg = fmt.Sprintf("Sandpit restored the Git hook %q in %s, which changed while the daemon was not running.", name, hooksDir)
		}
		alert(workspace.Alert{
			Kind:    events.AlertGitHookRestored,
			Message: msg,
			Details: map[string]string{"git_dir": db.Path, "file": name, "action": action},
		})
	}
	defer func() {
		if alerts > maxBaselineAlerts {
			alert(workspace.Alert{
				Kind:    events.AlertGitHookRestored,
				Message: fmt.Sprintf("Sandpit restored %d more Git hook files in %s.", alerts-maxBaselineAlerts, hooksDir),
				Details: map[string]string{"git_dir": db.Path},
			})
		}
	}()

	base := map[string]*baselineEntry{}
	for i := range db.Hooks {
		base[db.Hooks[i].Path] = &db.Hooks[i]
	}
	cur, err := scanTree(root, false)
	if err != nil {
		if rerr := root.RemoveAll(hooksDirName); rerr != nil {
			return
		}
		send(hooksDirName, "restored")
		cur = nil
	}
	// Remove what the baseline does not have, deepest paths first.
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
	for _, c := range extra {
		if err := root.RemoveAll(c.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if c.Kind != kindDir || c.Path == hooksDirName {
			send(c.Path, "removed")
		}
	}
	// Restore what changed or is missing, parents first. db.Hooks has
	// parents first.
	for i := range db.Hooks {
		want := &db.Hooks[i]
		now, err := scanOne(root, want.Path, false)
		if err == nil && sameEntry(now, want) {
			continue
		}
		if err == nil && now.Kind == kindDir && want.Kind == kindDir {
			_ = root.Chmod(want.Path, fs.FileMode(want.Mode))
			continue
		}
		if err == nil {
			if err := root.RemoveAll(want.Path); err != nil {
				continue
			}
		}
		if err := makeEntry(root, want); err != nil {
			if want.Kind != kindDir {
				send(want.Path, "lost")
			}
			continue
		}
		if want.Kind != kindDir || want.Path == hooksDirName {
			send(want.Path, "restored")
		}
	}
}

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
			return errors.New("the baseline has no content for the file")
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
// since the baseline and has keys that can run commands. It does not
// change the files. The alert names the keys, never their values.
func checkBaselineConfigs(root *os.Root, db dirBaseline, alert func(workspace.Alert)) {
	for _, c := range db.Configs {
		sum, data, ok := configSum(root, c.Name)
		if ok == c.Exists && sum == c.SHA256 {
			continue
		}
		if !ok {
			continue
		}
		file := filepath.Join(db.Path, c.Name)
		if data == nil {
			alert(workspace.Alert{
				Kind: events.AlertGitConfig,
				Message: fmt.Sprintf("The Git config %s changed into a symbolic link while the daemon was not running. Git on the host reads the file that it points to. "+
					"Examine it before you use Git in this repository.", file),
				Details: map[string]string{"git_dir": db.Path, "file": c.Name, "change": "symlink"},
			})
			continue
		}
		keys := workspace.DangerousKeys(data)
		if len(keys) == 0 {
			continue
		}
		alert(workspace.Alert{
			Kind: events.AlertGitConfig,
			Message: fmt.Sprintf("The Git config %s changed while the daemon was not running, and it has keys that can run commands on the host when you next use Git: %s. "+
				"Examine the file before you use Git in this repository.", file, cleanText(strings.Join(keys, ", "), maxErrText)),
			Details: map[string]string{"git_dir": db.Path, "file": c.Name, "keys": cleanText(strings.Join(keys, ","), maxErrText)},
		})
	}
}
