package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/fswatch"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

type alertLog struct {
	mu     sync.Mutex
	alerts []Alert
	// checks counts the checks of all the Git directories (guard.checked).
	checks int
}

// guardLimit is the time that a test waits for the guard. It is long,
// because a busy host can stop the guard for some seconds.
const guardLimit = 30 * time.Second

func (l *alertLog) add(a Alert) {
	l.mu.Lock()
	l.alerts = append(l.alerts, a)
	l.mu.Unlock()
}

func (l *alertLog) take() []Alert {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.alerts
	l.alerts = nil
	return out
}

func (l *alertLog) checked() {
	l.mu.Lock()
	l.checks++
	l.mu.Unlock()
}

// waitChecks waits until n more checks of all the Git directories ended.
func (l *alertLog) waitChecks(t *testing.T, n int) {
	t.Helper()
	count := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.checks
	}
	want := count() + n
	for deadline := time.Now().Add(guardLimit); count() < want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the guard ended %d checks, want %d", count(), want)
		}
	}
}

// settle waits until the guard has checked everything that changed before
// the call. The first check can already run at the call, and thus miss a
// change, so settle waits for the second one.
func (l *alertLog) settle(t *testing.T) {
	t.Helper()
	l.waitChecks(t, 2)
}

// wait waits until an alert matches, and returns all alerts so far.
func (l *alertLog) wait(t *testing.T, match func(Alert) bool) []Alert {
	t.Helper()
	deadline := time.Now().Add(guardLimit)
	var seen []Alert
	for time.Now().Before(deadline) {
		seen = append(seen, l.take()...)
		for _, a := range seen {
			if match(a) {
				return seen
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no matching alert; alerts: %+v", seen)
	return nil
}

func hookAlert(file, action string) func(Alert) bool {
	return func(a Alert) bool {
		return a.Kind == events.AlertGitHookRestored && a.Details["file"] == file && a.Details["action"] == action
	}
}

func configAlert(key string) func(Alert) bool {
	return func(a Alert) bool { return a.Kind == events.AlertGitConfig && a.Details["key"] == key }
}

// fakeGitDir makes a Git directory with hooks and a config file.
func fakeGitDir(t *testing.T) string {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	gd := filepath.Join(base, "repo", ".git")
	os.MkdirAll(filepath.Join(gd, "hooks", "lib"), 0o755)
	os.WriteFile(filepath.Join(gd, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(gd, "hooks", "pre-commit.sample"), []byte("#!/bin/sh\necho sample\n"), 0o755)
	os.WriteFile(filepath.Join(gd, "hooks", "pre-push"), []byte("#!/bin/sh\necho mine\n"), 0o750)
	os.WriteFile(filepath.Join(gd, "hooks", "lib", "util.sh"), []byte("x=1\n"), 0o644)
	os.WriteFile(filepath.Join(gd, "config"), []byte("[core]\n\tbare = false\n[alias]\n\tst = !git status\n"), 0o644)
	return gd
}

func startGuard(t *testing.T, dirs ...string) *alertLog {
	t.Helper()
	return startGuardAfter(t, func() {}, GuardConfig{Dirs: dirs})
}

// startGuardMoved starts the guard of gd for a test that renames a folder
// which the guard watches. move does the rename. On Windows, a watch is an
// open handle, and nobody can rename a folder above it, so move runs after
// the snapshot and before the guard adds its watches: a change that is made
// while the guard starts. On other systems, move runs under the watches.
//
// The guard has the folder of the repository as a root, as in a sandbox. On
// Windows this matters: os.OpenRoot does not let others rename the folder
// that it opens, but Root.OpenRoot does.
func startGuardMoved(t *testing.T, gd string, move func()) *alertLog {
	t.Helper()
	cfg := GuardConfig{Dirs: []string{gd}, Roots: []string{filepath.Dir(gd)}}
	if runtime.GOOS == "windows" {
		return startGuardAfter(t, move, cfg)
	}
	log := startGuardAfter(t, func() {}, cfg)
	move()
	return log
}

// startGuardAfter takes the snapshot, calls change and runs the guard.
func startGuardAfter(t *testing.T, change func(), cfg GuardConfig) *alertLog {
	t.Helper()
	oldI, oldD := guardInterval, guardDebounce
	guardInterval, guardDebounce = 300*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { guardInterval, guardDebounce = oldI, oldD })
	log := &alertLog{}
	cfg.Alert = log.add
	g := NewGuard(cfg)
	if n := len(g.impl.dirs); n != len(cfg.Dirs) {
		t.Fatalf("the guard has %d Git directories, want %d; alerts: %+v", n, len(cfg.Dirs), log.take())
	}
	change()
	log.run(t, g)
	return log
}

// run runs the guard until the end of the test. It returns when the guard
// has its watches and made its first check.
func (l *alertLog) run(t *testing.T, g *GitGuard) {
	t.Helper()
	g.impl.checked = l.checked
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	l.waitChecks(t, 1)
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	return waittest.ReadFile(t, p)
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

// TestGitGuardCheckNow checks that a check on request needs no timer: the user
// can run Git on the host as soon as a session ended.
func TestGitGuardCheckNow(t *testing.T) {
	gd := fakeGitDir(t)
	oldI, oldD := guardInterval, guardDebounce
	guardInterval, guardDebounce = time.Hour, time.Hour
	t.Cleanup(func() { guardInterval, guardDebounce = oldI, oldD })
	log := &alertLog{}
	g := NewGuard(GuardConfig{Dirs: []string{gd}, Alert: log.add})
	hook := filepath.Join(gd, "hooks", "post-checkout")

	// With no Run, there is nothing to wait for.
	g.CheckNow(t.Context())
	t.Run("running", func(t *testing.T) {
		log.run(t, g)
		for range 3 {
			if err := os.WriteFile(hook, []byte("#!/bin/sh\nevil\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			g.CheckNow(t.Context())
			if _, err := os.Lstat(hook); !os.IsNotExist(err) {
				t.Fatalf("the new hook stays: %v", err)
			}
			if as := log.take(); len(as) != 1 || !hookAlert("post-checkout", "removed")(as[0]) {
				t.Fatalf("alerts %+v", as)
			}
		}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		g.CheckNow(ended)
	})
	// After the end of Run, it returns too.
	g.CheckNow(t.Context())
}

func TestGitGuardHooks(t *testing.T) {
	gd := fakeGitDir(t)
	hooks := filepath.Join(gd, "hooks")
	// Windows has no execute bits: each file that can be written has the
	// mode 0666, and the read-only attribute gives 0444.
	pushMode, utilMode, otherMode := os.FileMode(0o750), os.FileMode(0o644), os.FileMode(0o755)
	if runtime.GOOS == "windows" {
		pushMode, utilMode, otherMode = 0o666, 0o666, 0o444
	}
	log := startGuard(t, gd)

	// A new hook is removed.
	os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\nevil\n"), 0o755)
	log.wait(t, hookAlert("post-checkout", "removed"))
	if _, err := os.Lstat(filepath.Join(hooks, "post-checkout")); !os.IsNotExist(err) {
		t.Errorf("new hook stays: %v", err)
	}

	// A changed sample is restored with its mode.
	os.WriteFile(filepath.Join(hooks, "pre-commit.sample"), []byte("#!/bin/sh\nevil\n"), 0o755)
	log.wait(t, hookAlert("pre-commit.sample", "restored"))
	if got := mustRead(t, filepath.Join(hooks, "pre-commit.sample")); got != "#!/bin/sh\necho sample\n" {
		t.Errorf("sample = %q", got)
	}

	// A new sample file is a new hook.
	os.WriteFile(filepath.Join(hooks, "post-merge.sample"), []byte("x"), 0o644)
	log.wait(t, hookAlert("post-merge.sample", "removed"))

	// A deleted hook comes back; a mode change is reverted.
	os.Remove(filepath.Join(hooks, "pre-push"))
	log.wait(t, hookAlert("pre-push", "restored"))
	if got := mustRead(t, filepath.Join(hooks, "pre-push")); got != "#!/bin/sh\necho mine\n" {
		t.Errorf("pre-push = %q", got)
	}
	if m := mode(t, filepath.Join(hooks, "pre-push")); m.Perm() != pushMode {
		t.Errorf("pre-push mode = %v", m)
	}
	os.Chmod(filepath.Join(hooks, "lib", "util.sh"), otherMode)
	log.wait(t, hookAlert("lib/util.sh", "restored"))
	if m := mode(t, filepath.Join(hooks, "lib", "util.sh")); m.Perm() != utilMode {
		t.Errorf("util.sh mode = %v", m)
	}

	// A changed file in a subfolder is restored.
	os.WriteFile(filepath.Join(hooks, "lib", "util.sh"), []byte("evil\n"), 0o644)
	log.wait(t, hookAlert("lib/util.sh", "restored"))
	if got := mustRead(t, filepath.Join(hooks, "lib", "util.sh")); got != "x=1\n" {
		t.Errorf("util.sh = %q", got)
	}

	// A hook replaced by a symbolic link is restored as a file, and the
	// link target does not change.
	outside := filepath.Join(t.TempDir(), "target")
	os.WriteFile(outside, []byte("outside"), 0o644)
	os.Remove(filepath.Join(hooks, "pre-push"))
	os.Symlink(outside, filepath.Join(hooks, "pre-push"))
	log.wait(t, hookAlert("pre-push", "restored"))
	if m := mode(t, filepath.Join(hooks, "pre-push")); !m.IsRegular() {
		t.Errorf("pre-push mode = %v", m)
	}
	if got := mustRead(t, outside); got != "outside" {
		t.Errorf("link target changed: %q", got)
	}
}

func TestGitGuardHooksFolderSymlink(t *testing.T) {
	gd := fakeGitDir(t)
	hooks := filepath.Join(gd, "hooks")
	// The hooks folder becomes a link to a folder outside the Git
	// directory, with an evil hook.
	evil := t.TempDir()
	os.WriteFile(filepath.Join(evil, "pre-commit"), []byte("evil"), 0o755)
	log := startGuardMoved(t, gd, func() {
		if err := os.Rename(hooks, filepath.Join(gd, "hooks.old")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(evil, hooks); err != nil {
			t.Fatal(err)
		}
	})
	log.wait(t, hookAlert("hooks", "restored"))
	// The guard sends this alert before it writes the files of the folder.
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(filepath.Join(hooks, "pre-push")); err == nil && len(b) > 0 {
			break
		}
	}
	fi, err := os.Lstat(hooks)
	if err != nil || !fi.IsDir() {
		t.Fatalf("hooks = %v, %v", fi, err)
	}
	if got := mustRead(t, filepath.Join(hooks, "pre-push")); got != "#!/bin/sh\necho mine\n" {
		t.Errorf("pre-push = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(hooks, "pre-commit")); !os.IsNotExist(err) {
		t.Error("evil hook in hooks")
	}
	// The folder outside is not changed.
	entries, _ := os.ReadDir(evil)
	if len(entries) != 1 || mustRead(t, filepath.Join(evil, "pre-commit")) != "evil" {
		t.Errorf("outside folder changed: %v", entries)
	}
}

func TestGitGuardNoHooksFolder(t *testing.T) {
	gd := fakeGitDir(t)
	os.RemoveAll(filepath.Join(gd, "hooks"))
	log := startGuard(t, gd)
	addHook(t, gd, "post-checkout")
	log.wait(t, hookAlert("post-checkout", "removed"))
	waitGone(t, filepath.Join(gd, "hooks"))
}

// addHook writes the hook name in the Git directory gd, while a guard runs.
// A check of the guard can remove a new hooks folder with no hook. So a new
// folder comes with its hook in one step.
func addHook(t *testing.T, gd, name string) {
	t.Helper()
	hooks := filepath.Join(gd, "hooks")
	dir := hooks
	if _, err := os.Stat(hooks); err != nil {
		dir = filepath.Join(t.TempDir(), "hooks")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho evil\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if dir != hooks {
		if err := os.Rename(dir, hooks); err != nil {
			t.Fatal(err)
		}
	}
}

func waitGone(t *testing.T, p string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s still exists", p)
}

func TestGitGuardConfig(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	log := startGuard(t, gd)

	// An atomic write (lock file and rename), as Git does it.
	writeAtomic := func(content string) {
		lock := cfg + ".lock"
		os.WriteFile(lock, []byte(content), 0o644)
		os.Rename(lock, cfg)
	}
	base := mustRead(t, cfg)
	evil := base + "[core]\n\tfsmonitor = /tmp/evil\n"
	writeAtomic(evil)
	alerts := log.wait(t, configAlert("core.fsmonitor"))
	for _, a := range alerts {
		if a.Details["key"] == "alias.st" {
			t.Errorf("alert for a key of the snapshot: %+v", a)
		}
		if strings.Contains(a.Message, "/tmp/evil") {
			t.Errorf("alert has the value: %s", a.Message)
		}
	}
	// The config is not reverted.
	if got := mustRead(t, cfg); got != evil {
		t.Errorf("config was changed: %q", got)
	}

	// An unrelated change does not alert again for the same value. A new
	// value for a known key alerts.
	writeAtomic(evil + "[user]\n\tname = x\n")
	log.settle(t)
	for _, a := range log.take() {
		if a.Kind == events.AlertGitConfig {
			t.Errorf("alert again: %+v", a)
		}
	}
	writeAtomic(strings.Replace(evil, "!git status", "!rm -rf ~", 1))
	log.wait(t, configAlert("alias.st"))

	// A config.worktree file counts too.
	os.WriteFile(filepath.Join(gd, "config.worktree"), []byte("[core]\n\thooksPath = /tmp\n"), 0o644)
	log.wait(t, func(a Alert) bool {
		return a.Kind == events.AlertGitConfig && a.Details["key"] == "core.hookspath" && a.Details["file"] == "config.worktree"
	})
}

func TestGitGuardReplacedDir(t *testing.T) {
	gd := fakeGitDir(t)
	log := startGuardMoved(t, gd, func() {
		if err := os.Rename(gd, gd+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(gd, "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	alerts := log.wait(t, func(a Alert) bool { return a.Kind == events.AlertGitConfig && a.Details["change"] == "replaced" })
	_ = alerts
	// The guard keeps the original folder and does not write in the new
	// one.
	log.settle(t)
	if _, err := os.Lstat(filepath.Join(gd, "hooks", "pre-push")); !os.IsNotExist(err) {
		t.Errorf("guard wrote in the new folder: %v", err)
	}
	for _, a := range log.take() {
		if a.Details["change"] == "replaced" {
			t.Errorf("second replaced alert: %+v", a)
		}
	}
}

func TestGitGuardPeriodic(t *testing.T) {
	gd := fakeGitDir(t)
	log := &alertLog{}
	g, err := NewGitGuard([]string{gd}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	// A change before Run is found at the start of Run.
	os.WriteFile(filepath.Join(gd, "hooks", "pre-rebase"), []byte("evil"), 0o755)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Run(ctx); close(done) }()
	// Run checks once more when it stops: wait for it, so that it does
	// not write in the folder while the test removes it.
	defer func() { cancel(); <-done }()
	log.wait(t, hookAlert("pre-rebase", "removed"))
	// A second Run at the same time fails.
	if err := g.Run(ctx); err == nil {
		t.Error("second Run: no error")
	}
}

func TestNewGitGuardErrors(t *testing.T) {
	if _, err := NewGitGuard([]string{filepath.Join(t.TempDir(), "missing")}, nil); err == nil {
		t.Error("missing folder: no error")
	}
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, nil, 0o644)
	if _, err := NewGitGuard([]string{f}, nil); err == nil {
		t.Error("file: no error")
	}
	if g, err := NewGitGuard(nil, nil); err != nil || g == nil {
		t.Errorf("no folders: %v", err)
	}
}

// TestGitGuardRealRepo guards a repository and a linked worktree. Normal
// Git use sends no alerts.
func TestGitGuardRealRepo(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	wt := filepath.Join(filepath.Dir(repo), "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "feature", wt)
	info, err := Inspect(wt)
	if err != nil {
		t.Fatal(err)
	}
	log := startGuard(t, info.GitDir, info.CommonDir)

	os.WriteFile(filepath.Join(wt, "new"), []byte("x"), 0o644)
	git(t, wt, "add", "new")
	git(t, wt, "commit", "-q", "-m", "work")
	git(t, repo, "status")
	git(t, repo, "config", "user.name", "Someone")
	log.settle(t)
	if a := log.take(); len(a) != 0 {
		t.Fatalf("alerts for normal Git use: %+v", a)
	}

	git(t, wt, "config", "core.sshCommand", "ssh -i /tmp/key")
	log.wait(t, configAlert("core.sshcommand"))
	os.WriteFile(filepath.Join(info.CommonDir, "hooks", "post-commit"), []byte("#!/bin/sh\nevil\n"), 0o755)
	log.wait(t, hookAlert("post-commit", "removed"))
}

// writeConfigAtomic writes a Git config file with a lock file and a rename,
// as Git does.
func writeConfigAtomic(t *testing.T, file, content string) {
	t.Helper()
	lock := file + ".lock"
	if err := os.WriteFile(lock, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(lock, file); err != nil {
		t.Fatal(err)
	}
}

// A dangerous value that the user removed and the agent writes again
// alerts again, also in a config file that was removed and made again.
func TestGitGuardConfigComesBack(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	log := startGuard(t, gd)
	base := mustRead(t, cfg)
	evil := base + "[core]\n\tfsmonitor = /tmp/evil\n"
	writeConfigAtomic(t, cfg, evil)
	log.wait(t, configAlert("core.fsmonitor"))
	// The user removes the value, and the guard checks the clean file.
	writeConfigAtomic(t, cfg, base)
	log.settle(t)
	log.take()
	writeConfigAtomic(t, cfg, evil)
	log.wait(t, configAlert("core.fsmonitor"))

	wt := filepath.Join(gd, "config.worktree")
	inWorktree := func(key string) func(Alert) bool {
		return func(a Alert) bool {
			return a.Kind == events.AlertGitConfig && a.Details["key"] == key && a.Details["file"] == "config.worktree"
		}
	}
	os.WriteFile(wt, []byte("[core]\n\tsshCommand = ssh -i /tmp/k\n"), 0o644)
	log.wait(t, inWorktree("core.sshcommand"))
	os.Remove(wt)
	log.settle(t)
	log.take()
	os.WriteFile(wt, []byte("[core]\n\tsshCommand = ssh -i /tmp/k\n"), 0o644)
	log.wait(t, inWorktree("core.sshcommand"))

	// core.worktree makes Git write files in another folder.
	writeConfigAtomic(t, cfg, evil+"[core]\n\tworktree = /home\n")
	alerts := log.wait(t, configAlert("core.worktree"))
	for _, a := range alerts {
		if a.Details["key"] == "core.fsmonitor" {
			t.Errorf("alert again for a value that stayed: %+v", a)
		}
	}
}

// The snapshot hashes each hook, also past the budget for the content, so
// that the guard never removes a hook that did not change.
func TestGitGuardLargeHooksStay(t *testing.T) {
	gd := fakeGitDir(t)
	hooks := filepath.Join(gd, "hooks")
	n := maxHookBytes/maxHookFile + 2
	name := func(i int) string { return filepath.Join(hooks, fmt.Sprintf("big%02d", i)) }
	for i := range n {
		os.WriteFile(name(i), bytes.Repeat([]byte{byte('a' + i)}, maxHookFile), 0o755)
	}
	log := startGuard(t, gd)
	log.settle(t)
	if a := log.take(); len(a) != 0 {
		t.Fatalf("alerts with no change: %+v", a)
	}
	for i := range n {
		if fi, err := os.Stat(name(i)); err != nil || fi.Size() != maxHookFile {
			t.Fatalf("hook %d: %v %v", i, fi, err)
		}
	}
	if got := mustRead(t, filepath.Join(hooks, "pre-push")); got != "#!/bin/sh\necho mine\n" {
		t.Fatalf("pre-push = %q", got)
	}
	// A change of a hook whose content the snapshot does not have removes
	// the hook.
	os.WriteFile(name(n-1), []byte("#!/bin/sh\necho evil\n"), 0o755)
	log.wait(t, hookAlert(fmt.Sprintf("big%02d", n-1), "lost"))
	if _, err := os.Lstat(name(n - 1)); !os.IsNotExist(err) {
		t.Fatalf("the changed hook stays: %v", err)
	}
}

func movedAlertMatch(a Alert) bool {
	return a.Kind == events.AlertGitHookRestored && a.Details["action"] == "moved"
}

// quarantined returns the folders that the guard moved away.
func quarantined(t *testing.T, gd string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(gd, quarantinePrefix+"hooks-*"))
	return m
}

// unlockOnCleanup gives the owner the rights on the hooks folders again, so
// that the test can remove its folders.
func unlockOnCleanup(t *testing.T, gd string) {
	t.Cleanup(func() {
		for _, p := range append(quarantined(t, gd), filepath.Join(gd, "hooks"), gd) {
			unlockFolder(p)
		}
	})
}

// Rootless, guest root can make a hooks folder that the user can search
// but not read, or not change. Git on the host still runs the hooks in it.
// The guard moves the folder away and makes it again from the snapshot. On
// Windows, an access list can do the same.
func TestGitGuardHooksFolderNotReadable(t *testing.T) {
	needLocks(t)
	gd := fakeGitDir(t)
	hooks := filepath.Join(gd, "hooks")
	evil := filepath.Join(hooks, "pre-commit")
	hooksMode := mode(t, hooks).Perm()
	unlockOnCleanup(t, gd)
	log := startGuard(t, gd)

	// lockEvil adds an evil hook and locks the hooks folder. When the guard
	// removes the hook before the lock, it tries again.
	lockEvil := func(l folderLock) {
		t.Helper()
		before := len(quarantined(t, gd))
		for range 20 {
			os.WriteFile(evil, []byte("#!/bin/sh\necho evil\n"), 0o755)
			l.apply(t, hooks)
			if _, err := os.Lstat(evil); err == nil || len(quarantined(t, gd)) > before {
				return
			}
			unlockFolder(hooks)
		}
		t.Fatalf("%s: cannot lock the folder with the hook", l.name)
	}
	// moveEvil calls lockEvil until the guard moves the folder away. On
	// Windows, a removal of the hook that started before the lock can end
	// after it. The guard then finds no evil hook, and it leaves a folder
	// that it can read.
	removed := hookAlert("pre-commit", "removed")
	moveEvil := func(l folderLock) (alerts []Alert) {
		t.Helper()
		for range 20 {
			before := len(quarantined(t, gd))
			lockEvil(l)
			for {
				got := log.wait(t, func(a Alert) bool { return movedAlertMatch(a) || removed(a) })
				alerts = append(alerts, got...)
				if slices.ContainsFunc(got, movedAlertMatch) {
					return alerts
				}
				_, evilErr := os.Lstat(evil)
				_, readErr := os.ReadDir(hooks)
				if os.IsNotExist(evilErr) && readErr == nil && len(quarantined(t, gd)) == before {
					break
				}
			}
			unlockFolder(hooks)
		}
		t.Fatalf("%s: the guard always removed the hook before the lock", l.name)
		return nil
	}
	for i, l := range []folderLock{lockRead, lockWrite} {
		alerts := moveEvil(l)
		for _, a := range alerts {
			if a.Details["action"] == "failed" {
				t.Fatalf("%s: failed alert: %+v", l.name, a)
			}
		}
		if _, err := os.Lstat(evil); !os.IsNotExist(err) {
			t.Fatalf("%s: the hook stays: %v", l.name, err)
		}
		if got := mustRead(t, filepath.Join(hooks, "pre-push")); got != "#!/bin/sh\necho mine\n" {
			t.Fatalf("%s: pre-push = %q", l.name, got)
		}
		if m := mode(t, hooks); m.Perm() != hooksMode {
			t.Fatalf("%s: hooks mode %v, want %v", l.name, m, hooksMode)
		}
		if q := quarantined(t, gd); len(q) != i+1 {
			t.Fatalf("%s: moved folders %v", l.name, q)
		}
	}
	// The Git directory is not writable: on Unix, the guard gives the owner
	// the write right again. The guard does not change an access list of
	// Windows. There it must tell the user that the hooks folder is not
	// safe.
	lockEvil(lockRead)
	lockWrite.apply(t, gd)
	alerts := log.wait(t, func(a Alert) bool {
		return movedAlertMatch(a) || runtime.GOOS == "windows" && a.Details["action"] == "failed"
	})
	if !slices.ContainsFunc(alerts, movedAlertMatch) {
		return
	}
	if _, err := os.Lstat(evil); !os.IsNotExist(err) {
		t.Fatalf("the hook stays: %v", err)
	}
}

// A hooks folder that the guard cannot read at the snapshot is moved away,
// and the config checks still run.
func TestNewGitGuardHooksFolderNotReadable(t *testing.T) {
	needLocks(t)
	gd := fakeGitDir(t)
	hooks := filepath.Join(gd, "hooks")
	os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\necho evil\n"), 0o755)
	unlockOnCleanup(t, gd)
	lockRead.apply(t, hooks)
	log := startGuard(t, gd)
	log.wait(t, movedAlertMatch)
	if _, err := os.Lstat(hooks); !os.IsNotExist(err) {
		t.Fatalf("the hooks folder stays: %v", err)
	}
	writeConfigAtomic(t, filepath.Join(gd, "config"), mustRead(t, filepath.Join(gd, "config"))+"[core]\n\tfsmonitor = x\n")
	log.wait(t, configAlert("core.fsmonitor"))
}

// A Git directory that the guard cannot open gives a failed alert, and the
// guard does not verify it.
func TestGitGuardCannotOpen(t *testing.T) {
	needLocks(t)
	gd := fakeGitDir(t)
	t.Cleanup(func() { unlockFolder(gd) })
	lockRead.apply(t, gd)
	log := &alertLog{}
	g := NewGuard(GuardConfig{Dirs: []string{gd}, Alert: log.add})
	if g.CheckOnce() {
		t.Fatal("CheckOnce verified a Git directory that it cannot open")
	}
	if a := log.take(); len(a) != 1 || a[0].Details["action"] != "failed" || a[0].Details["git_dir"] != gd {
		t.Fatalf("alerts %+v", a)
	}
}

func startGuardWith(t *testing.T, cfg GuardConfig) *alertLog {
	t.Helper()
	oldI, oldD := guardInterval, guardDebounce
	guardInterval, guardDebounce = 100*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { guardInterval, guardDebounce = oldI, oldD })
	log := &alertLog{}
	cfg.Alert = log.add
	log.run(t, NewGuard(cfg))
	return log
}

func hookIn(gitDir, file, action string) func(Alert) bool {
	return func(a Alert) bool {
		return a.Kind == events.AlertGitHookRestored && a.Details["git_dir"] == gitDir && a.Details["file"] == file && a.Details["action"] == action
	}
}

// workspaceWithRepos makes a workspace repository with a submodule, a
// nested repository and a linked worktree whose Git directory is in the
// main Git directory.
func workspaceWithRepos(t *testing.T) (ws, outside string) {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	src := filepath.Join(base, "sub-src")
	os.MkdirAll(src, 0o755)
	git(t, src, "init", "-q")
	os.WriteFile(filepath.Join(src, "s"), []byte("s\n"), 0o644)
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "s")
	ws = filepath.Join(base, "ws")
	os.MkdirAll(ws, 0o755)
	git(t, ws, "init", "-q")
	os.WriteFile(filepath.Join(ws, "a"), []byte("a\n"), 0o644)
	git(t, ws, "add", ".")
	git(t, ws, "commit", "-q", "-m", "a")
	git(t, ws, "-c", "protocol.file.allow=always", "submodule", "add", "-q", src, "sub")
	git(t, ws, "commit", "-q", "-m", "sub")
	os.MkdirAll(filepath.Join(ws, "vendor", "lib"), 0o755)
	git(t, filepath.Join(ws, "vendor", "lib"), "init", "-q")
	git(t, ws, "worktree", "add", "-q", "-b", "wt", filepath.Join(ws, "wt"))
	outside = filepath.Join(base, "outside")
	os.MkdirAll(outside, 0o755)
	git(t, outside, "init", "-q")
	return ws, filepath.Join(outside, ".git")
}

// The guard also guards submodule, worktree and nested Git directories in
// the folders that the sandbox can write, and repositories that the agent
// makes later. It never changes a Git directory outside these folders.
func TestGitGuardFindsGitDirs(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ws, outside := workspaceWithRepos(t)
	top := filepath.Join(ws, ".git")
	sub := filepath.Join(top, "modules", "sub")
	nested := filepath.Join(ws, "vendor", "lib", ".git")
	linked := filepath.Join(top, "worktrees", "wt")
	// A ".git" file that names a Git directory outside the folders.
	os.MkdirAll(filepath.Join(ws, "fake"), 0o755)
	os.WriteFile(filepath.Join(ws, "fake", ".git"), []byte("gitdir: "+outside+"\n"), 0o644)
	os.WriteFile(filepath.Join(outside, "hooks", "pre-commit"), []byte("#!/bin/sh\necho mine\n"), 0o755)

	found, complete := FindGitDirs([]string{top}, []string{ws}, nil)
	sort.Strings(found)
	want := []string{sub, linked, nested}
	sort.Strings(want)
	if !complete || !slices.Equal(found, want) {
		t.Fatalf("FindGitDirs = %v %v, want %v", found, complete, want)
	}

	log := startGuardWith(t, GuardConfig{Dirs: []string{top}, Roots: []string{ws}})
	for _, gd := range []string{sub, nested, linked} {
		addHook(t, gd, "post-checkout")
		log.wait(t, hookIn(gd, "post-checkout", "removed"))
	}
	git(t, filepath.Join(ws, "sub"), "config", "core.fsmonitor", "sh -c evil")
	log.wait(t, func(a Alert) bool { return a.Details["git_dir"] == sub && a.Details["key"] == "core.fsmonitor" })

	// A repository that the agent makes later, with a hook.
	later := filepath.Join(ws, "later")
	os.MkdirAll(later, 0o755)
	git(t, later, "init", "-q")
	os.WriteFile(filepath.Join(later, ".git", "hooks", "pre-commit"), []byte("#!/bin/sh\necho evil\n"), 0o755)
	log.wait(t, hookIn(filepath.Join(later, ".git"), "pre-commit", "removed"))
	if _, err := os.Stat(filepath.Join(later, ".git", "hooks", "pre-commit.sample")); err != nil {
		t.Fatalf("the sample hook is gone: %v", err)
	}
	// The Git directory outside the folders is not changed, and the
	// core.worktree that Git gives a submodule does not alert.
	log.settle(t)
	for _, a := range log.take() {
		if a.Details["git_dir"] == outside || a.Details["key"] == "core.worktree" {
			t.Fatalf("alert %+v", a)
		}
	}
	if got := mustRead(t, filepath.Join(outside, "hooks", "pre-commit")); got != "#!/bin/sh\necho mine\n" {
		t.Fatalf("the hook outside changed: %q", got)
	}
}

// A Git directory in New keeps only its sample hooks; each dangerous
// config value alerts.
func TestGitGuardNewDir(t *testing.T) {
	needGit(t)
	isolateGit(t)
	base, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(base, "r")
	os.MkdirAll(repo, 0o755)
	git(t, repo, "init", "-q")
	gd := filepath.Join(repo, ".git")
	os.WriteFile(filepath.Join(gd, "hooks", "pre-commit"), []byte("#!/bin/sh\necho evil\n"), 0o755)
	git(t, repo, "config", "core.hooksPath", "/tmp")
	log := &alertLog{}
	if !NewGuard(GuardConfig{New: []string{gd}, Roots: []string{base}, Alert: log.add}).CheckOnce() {
		t.Fatal("CheckOnce did not verify")
	}
	alerts := log.take()
	if !slices.ContainsFunc(alerts, hookIn(gd, "pre-commit", "removed")) || !slices.ContainsFunc(alerts, configAlert("core.hookspath")) {
		t.Fatalf("alerts %+v", alerts)
	}
	if _, err := os.Stat(filepath.Join(gd, "hooks", "pre-commit.sample")); err != nil {
		t.Fatal(err)
	}
	// Not in a root: the guard does not touch it.
	os.WriteFile(filepath.Join(gd, "hooks", "pre-commit"), []byte("#!/bin/sh\necho mine\n"), 0o755)
	NewGuard(GuardConfig{New: []string{gd}, Roots: []string{filepath.Join(base, "other")}}).CheckOnce()
	if _, err := os.Stat(filepath.Join(gd, "hooks", "pre-commit")); err != nil {
		t.Fatal(err)
	}
}

// The guard ends its watches on the hooks folder before it moves the folder
// away: on Windows, a watch on a subfolder blocks the rename.
func TestGitGuardUnwatchHooks(t *testing.T) {
	gd := fakeGitDir(t)
	g := &guard{}
	w, err := fswatch.New()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	g.w = w
	d := g.addDir(gd, dirTrusted|dirPrimary)
	if d == nil {
		t.Fatal("no guard")
	}
	defer d.root.Close()
	g.watch()
	if n := len(w.List()); n != 3 {
		t.Fatalf("watches %q", w.List())
	}
	d.unwatch()
	if l := w.List(); !slices.Equal(l, []string{gd}) {
		t.Fatalf("watches after unwatch: %q", l)
	}
	if _, err := MoveHooksAside(d.root); err != nil {
		t.Fatal(err)
	}
}
