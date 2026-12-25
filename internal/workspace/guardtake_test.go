package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
)

// keepLog is a GuardConfig.Keep that writes the copies into a folder.
type keepLog struct {
	mu    sync.Mutex
	dir   string
	fail  error
	taken []TakenFile
}

func (k *keepLog) keep(t *TakenFile) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fail != nil {
		return k.fail
	}
	k.taken = append(k.taken, *t)
	t.ID, t.Copy = fmt.Sprint(len(k.taken)), filepath.Join(k.dir, strings.ReplaceAll(t.File, "/", "_")+"-"+t.SHA256[:8])
	return os.WriteFile(t.Copy, t.Content, 0o600)
}

func (k *keepLog) last(t *testing.T) TakenFile {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.taken) == 0 {
		t.Fatal("the guard gave no copy")
	}
	return k.taken[len(k.taken)-1]
}

// guardWithKeep runs a guard that keeps copies and reverts config values.
func guardWithKeep(t *testing.T, cfg GuardConfig) (*GitGuard, *alertLog, *keepLog) {
	t.Helper()
	oldI, oldD := guardInterval, guardDebounce
	guardInterval, guardDebounce = 300*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { guardInterval, guardDebounce = oldI, oldD })
	log, k := &alertLog{}, &keepLog{dir: t.TempDir()}
	cfg.Alert, cfg.Keep, cfg.RevertConfig = log.add, k.keep, true
	g := NewGuard(cfg)
	runGuard(t, g)
	return g, log, k
}

func findAlert(t *testing.T, as []Alert, match func(Alert) bool) Alert {
	t.Helper()
	i := slices.IndexFunc(as, match)
	if i < 0 {
		t.Fatalf("no alert matches: %+v", as)
	}
	return as[i]
}

func TestGitGuardKeepsHooks(t *testing.T) {
	gd := fakeGitDir(t)
	hooks := filepath.Join(gd, "hooks")
	_, log, k := guardWithKeep(t, GuardConfig{Dirs: []string{gd}})

	// A new hook goes into the copies.
	mine := "#!/bin/sh\nexec pre-commit\n"
	os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte(mine), 0o755)
	a := findAlert(t, log.wait(t, hookAlert("pre-commit", "removed")), hookAlert("pre-commit", "removed"))
	got := k.last(t)
	if string(got.Content) != mine || got.File != "hooks/pre-commit" || got.GitDir != gd || got.SHA256 == "" {
		t.Errorf("copy = %+v", got)
	}
	if a.Taken == nil || a.Taken.Copy == "" || a.Taken.InGitDir || a.Taken.Content != nil {
		t.Fatalf("alert = %+v, taken %+v", a, a.Taken)
	}
	if !strings.Contains(a.Message, a.Taken.Copy) || mustRead(t, a.Taken.Copy) != mine {
		t.Errorf("the message does not name the copy %s: %s", a.Taken.Copy, a.Message)
	}

	// The changed version of a hook of the snapshot is a copy too.
	os.WriteFile(filepath.Join(hooks, "pre-push"), []byte("changed\n"), 0o750)
	log.wait(t, hookAlert("pre-push", "restored"))
	if got := k.last(t); string(got.Content) != "changed\n" || got.File != "hooks/pre-push" {
		t.Errorf("copy of the changed hook = %+v", got)
	}
	if got := mustRead(t, filepath.Join(hooks, "pre-push")); got != "#!/bin/sh\necho mine\n" {
		t.Errorf("pre-push = %q", got)
	}

	// A symbolic link gives its target.
	os.Symlink("/some/hook", filepath.Join(hooks, "post-merge"))
	log.wait(t, hookAlert("post-merge", "removed"))
	if got := k.last(t); got.Target != "/some/hook" || got.Mode&fs.ModeSymlink == 0 {
		t.Errorf("copy of the link = %+v", got)
	}

	// No file of the guard stays in the Git directory.
	if left := quarantined(t, gd); len(left) != 0 {
		t.Errorf("files in the Git directory: %q", left)
	}

	// With no place for the copy, the file stays in the Git directory.
	k.mu.Lock()
	k.fail = errors.New("no space")
	k.mu.Unlock()
	os.WriteFile(filepath.Join(hooks, "post-commit"), []byte("keep me"), 0o755)
	a = findAlert(t, log.wait(t, hookAlert("post-commit", "removed")), hookAlert("post-commit", "removed"))
	if a.Taken == nil || !a.Taken.InGitDir || filepath.Dir(a.Taken.Copy) != gd || mustRead(t, a.Taken.Copy) != "keep me" {
		t.Errorf("taken = %+v", a.Taken)
	}
	if !strings.Contains(a.Message, a.Taken.Copy) {
		t.Errorf("the message does not name the file: %s", a.Message)
	}
}

// A hooks folder with too many files is moved away with its files.
func TestGitGuardMovesLargeFolder(t *testing.T) {
	gd := fakeGitDir(t)
	log := &alertLog{}
	g := NewGuard(GuardConfig{Dirs: []string{gd}, Alert: log.add})
	os.Mkdir(filepath.Join(gd, "hooks", "many"), 0o755)
	for i := range maxHookEntries + 2 {
		os.WriteFile(filepath.Join(gd, "hooks", "many", string(rune('a'+i%26))+strings.Repeat("x", i/26)), nil, 0o644)
	}
	if !g.CheckOnce() {
		t.Error("the guard did not verify the folder")
	}
	a := findAlert(t, log.take(), movedAlertMatch)
	if _, err := os.Stat(filepath.Join(a.Details["moved_to"], "many", "a")); err != nil {
		t.Errorf("the files are gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(gd, "hooks", "many")); !os.IsNotExist(err) {
		t.Errorf("the folder stays: %v", err)
	}
	if got := mustRead(t, filepath.Join(gd, "hooks", "pre-push")); got != "#!/bin/sh\necho mine\n" {
		t.Errorf("pre-push = %q", got)
	}
}

func configAction(key, action string) func(Alert) bool {
	return func(a Alert) bool { return configAlert(key)(a) && a.Details["action"] == action }
}

func TestGitGuardRevertsConfig(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	if runtime.GOOS != "windows" {
		os.Chmod(cfg, 0o640)
	}
	_, log, k := guardWithKeep(t, GuardConfig{Dirs: []string{gd}})

	writeConfigAtomic(t, cfg, base+"[core]\n\tfsmonitor = /tmp/evil\n\tautocrlf = input\n")
	a := findAlert(t, log.wait(t, configAction("core.fsmonitor", "removed")), configAlert("core.fsmonitor"))
	if got := mustRead(t, cfg); got != base+"[core]\n\tautocrlf = input\n" {
		t.Errorf("config = %q", got)
	}
	if got := k.last(t); got.Key != "core.fsmonitor" || got.File != "config" || string(got.Content) != "[core]\n\tfsmonitor = \"/tmp/evil\"\n" {
		t.Errorf("copy = %+v", got)
	}
	if strings.Contains(a.Message, "/tmp/evil") || !strings.Contains(a.Message, a.Taken.Copy) {
		t.Errorf("message = %s", a.Message)
	}

	// The value of the snapshot comes back. A value that the snapshot does
	// not have goes, and the file keeps its mode.
	writeConfigAtomic(t, cfg, strings.Replace(base, "!git status", "!evil", 1))
	log.wait(t, configAction("alias.st", "restored"))
	if got := mustRead(t, cfg); got != "[core]\n\tbare = false\n[alias]\n[alias]\n\tst = \"!git status\"\n" {
		t.Errorf("config = %q", got)
	}

	// The keys of the snapshot can go and come back, also in the other file.
	writeConfigAtomic(t, cfg, "[core]\n\tbare = false\n")
	time.Sleep(200 * time.Millisecond)
	writeConfigAtomic(t, filepath.Join(gd, "config.worktree"), "[alias]\n\tst = !git status\n")
	// A pager and an editor that only select a common program stay.
	common := "[core]\n\tpager = cat\n\teditor = true\n"
	writeConfigAtomic(t, cfg, common)
	time.Sleep(700 * time.Millisecond)
	for _, a := range log.take() {
		if a.Kind == events.AlertGitConfig {
			t.Errorf("alert for a trusted value: %+v", a)
		}
	}
	if got := mustRead(t, cfg); got != common {
		t.Errorf("config = %q", got)
	}
	if left := quarantined(t, gd); len(left) != 0 {
		t.Errorf("files in the Git directory: %q", left)
	}
}

// The guard waits for the lock of Git, and an old lock does not stop it for
// ever.
func TestGitGuardConfigLock(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	log, k := &alertLog{}, &keepLog{dir: t.TempDir()}
	g := NewGuard(GuardConfig{Dirs: []string{gd}, Alert: log.add, Keep: k.keep, RevertConfig: true})
	d := g.impl.dirs[0]
	evil := strings.Replace(base, "[core]\n", "[core]\n\tfsmonitor = evil\n", 1)
	os.WriteFile(cfg, []byte(evil), 0o644)
	os.WriteFile(cfg+".lock", []byte("git"), 0o644)
	d.checkConfigs(log.add, false)
	if got := mustRead(t, cfg); got != evil || len(log.take()) != 0 {
		t.Fatalf("the guard did not wait for the lock: %q", got)
	}
	d.configs["config"].locked = time.Now().Add(-configLockWait)
	d.checkConfigs(log.add, false)
	if got := mustRead(t, cfg); got != base {
		t.Errorf("config = %q", got)
	}
	if got := mustRead(t, cfg+".lock"); got != "git" {
		t.Errorf("lock = %q", got)
	}
	findAlert(t, log.take(), configAction("core.fsmonitor", "removed"))
	// The last check does not wait.
	os.WriteFile(cfg, []byte(evil), 0o644)
	d.checkConfigs(log.add, true)
	if got := mustRead(t, cfg); got != base {
		t.Errorf("config after the last check = %q", got)
	}
}

// With no place for the copy, the value stays and the user gets an alert.
func TestGitGuardConfigNoCopy(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	_, log, k := guardWithKeep(t, GuardConfig{Dirs: []string{gd}})
	k.mu.Lock()
	k.fail = errors.New("no space")
	k.mu.Unlock()
	evil := mustRead(t, cfg) + "[core]\n\tfsmonitor = evil\n"
	writeConfigAtomic(t, cfg, evil)
	log.wait(t, configAction("core.fsmonitor", "found"))
	if got := mustRead(t, cfg); got != evil {
		t.Errorf("config = %q", got)
	}
	if _, err := os.Lstat(cfg + ".lock"); !os.IsNotExist(err) {
		t.Errorf("the lock stays: %v", err)
	}
}

// The guard finds the values that came after an earlier snapshot.
func TestGitGuardKnownConfig(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	known := map[string]map[string][]byte{gd: {"config": DangerousConfig([]byte(base))}}
	os.WriteFile(cfg, []byte(strings.Replace(base, "[core]\n", "[core]\n\tsshCommand = evil\n", 1)), 0o644)
	log, k := &alertLog{}, &keepLog{dir: t.TempDir()}
	if !NewGuard(GuardConfig{Dirs: []string{gd}, Alert: log.add, Keep: k.keep, RevertConfig: true, Known: known}).CheckOnce() {
		t.Error("the guard did not verify the Git directory")
	}
	if got := mustRead(t, cfg); got != base {
		t.Errorf("config = %q", got)
	}
	if as := log.take(); len(as) != 1 || !configAction("core.sshcommand", "removed")(as[0]) {
		t.Errorf("alerts = %+v", as)
	}
}

func TestGitGuardPutBack(t *testing.T) {
	gd := fakeGitDir(t)
	os.RemoveAll(filepath.Join(gd, "hooks"))
	cfg := filepath.Join(gd, "config")
	g, log, k := guardWithKeep(t, GuardConfig{Dirs: []string{gd}})
	hook := filepath.Join(gd, "hooks", "d", "pre-commit")
	putBack := func(f TakenFile) (old *TakenFile) {
		t.Helper()
		g.Hold(func() {
			var err error
			if old, err = PutBack(f, nil, k.keep); err != nil {
				t.Fatalf("PutBack: %v", err)
			}
			if !g.Trust(f) {
				t.Fatal("Trust = false")
			}
		})
		return old
	}
	os.MkdirAll(filepath.Dir(hook), 0o755)
	os.WriteFile(hook, []byte("#!/bin/sh\nmine\n"), 0o755)
	log.wait(t, hookAlert("d/pre-commit", "removed"))
	waitGone(t, filepath.Join(gd, "hooks"))
	if old := putBack(k.last(t)); old != nil {
		t.Errorf("PutBack replaced %+v", old)
	}
	writeConfigAtomic(t, cfg, mustRead(t, cfg)+"[core]\n\thooksPath = .husky/_\n\tpager = mine\n")
	log.wait(t, configAction("core.hookspath", "removed"))
	i := slices.IndexFunc(k.taken, func(f TakenFile) bool { return f.Key == "core.hookspath" })
	putBack(k.taken[i])
	time.Sleep(700 * time.Millisecond)
	for _, a := range log.take() {
		if a.Details["key"] != "core.pager" {
			t.Errorf("alert for a trusted item: %+v", a)
		}
	}
	if got := mustRead(t, hook); got != "#!/bin/sh\nmine\n" {
		t.Errorf("hook = %q", got)
	}
	if m := mode(t, hook); runtime.GOOS != "windows" && m.Perm() != 0o755 {
		t.Errorf("mode = %v", m)
	}
	if got := mustRead(t, cfg); !strings.Contains(got, `hookspath = ".husky/_"`) || strings.Contains(got, "pager") {
		t.Errorf("config = %q", got)
	}
	// The guard now restores the hook that came back.
	os.WriteFile(hook, []byte("evil"), 0o755)
	log.wait(t, hookAlert("d/pre-commit", "restored"))
	if got := mustRead(t, hook); got != "#!/bin/sh\nmine\n" {
		t.Errorf("hook = %q", got)
	}
	// The user wants the changed hook. The earlier one is then a copy.
	old := putBack(k.last(t))
	if got := mustRead(t, hook); got != "evil" {
		t.Errorf("hook = %q", got)
	}
	if old == nil || old.InGitDir || mustRead(t, old.Copy) != "#!/bin/sh\nmine\n" {
		t.Errorf("replaced = %+v", old)
	}
	// Another value of a key.
	cv := TakenFile{GitDir: gd, File: "config", Key: "core.hookspath", Content: []byte("[core]\n\thookspath = other\n")}
	if old := putBack(cv); old == nil || !strings.Contains(mustRead(t, old.Copy), ".husky/_") {
		t.Errorf("replaced = %+v", old)
	}
	if old := putBack(cv); old != nil {
		t.Errorf("the same value replaced %+v", old)
	}
	if _, err := PutBack(TakenFile{GitDir: gd, File: "hooks/d", Mode: 0o755}, nil, k.keep); !errors.Is(err, fs.ErrExist) {
		t.Errorf("PutBack over a folder = %v", err)
	}
	for _, f := range []string{"hooks/../config", "config", "hooks", "hooks//x", "/hooks/x"} {
		if _, err := PutBack(TakenFile{GitDir: gd, File: f, Mode: 0o755}, nil, k.keep); err == nil {
			t.Errorf("PutBack accepts %q", f)
		}
	}
	if _, err := PutBack(TakenFile{GitDir: gd, File: "config", Key: "core.pager", Content: []byte("[core]\n\tfsmonitor = x\n")}, nil, k.keep); err == nil {
		t.Error("PutBack accepts another key")
	}
}
