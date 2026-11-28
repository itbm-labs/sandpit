package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/events"
)

type alertLog struct {
	mu     sync.Mutex
	alerts []Alert
}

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

// waitAlerts waits until an alert matches, and returns all alerts so far.
func (l *alertLog) wait(t *testing.T, match func(Alert) bool) []Alert {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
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
	oldI, oldD := guardInterval, guardDebounce
	guardInterval, guardDebounce = 300*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { guardInterval, guardDebounce = oldI, oldD })
	log := &alertLog{}
	g, err := NewGitGuard(dirs, log.add)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	// Let the watcher start.
	time.Sleep(50 * time.Millisecond)
	return log
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

func TestGitGuardHooks(t *testing.T) {
	gd := fakeGitDir(t)
	hooks := filepath.Join(gd, "hooks")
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
	if m := mode(t, filepath.Join(hooks, "pre-push")); m.Perm() != 0o750 {
		t.Errorf("pre-push mode = %v", m)
	}
	os.Chmod(filepath.Join(hooks, "lib", "util.sh"), 0o755)
	log.wait(t, hookAlert("lib/util.sh", "restored"))
	if m := mode(t, filepath.Join(hooks, "lib", "util.sh")); m.Perm() != 0o644 {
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
	log := startGuard(t, gd)

	// The hooks folder becomes a link to a folder outside the Git
	// directory, with an evil hook.
	evil := t.TempDir()
	os.WriteFile(filepath.Join(evil, "pre-commit"), []byte("evil"), 0o755)
	os.Rename(hooks, filepath.Join(gd, "hooks.old"))
	os.Symlink(evil, hooks)
	log.wait(t, hookAlert("hooks", "restored"))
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
	os.MkdirAll(filepath.Join(gd, "hooks"), 0o755)
	os.WriteFile(filepath.Join(gd, "hooks", "post-checkout"), []byte("evil"), 0o755)
	log.wait(t, hookAlert("post-checkout", "removed"))
	waitGone(t, filepath.Join(gd, "hooks"))
}

func waitGone(t *testing.T, p string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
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
	time.Sleep(400 * time.Millisecond)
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
	log := startGuard(t, gd)
	os.Rename(gd, gd+".moved")
	os.MkdirAll(filepath.Join(gd, "hooks"), 0o755)
	alerts := log.wait(t, func(a Alert) bool { return a.Kind == events.AlertGitConfig && a.Details["change"] == "replaced" })
	_ = alerts
	// The guard keeps the original folder and does not write in the new
	// one.
	time.Sleep(400 * time.Millisecond)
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
	defer cancel()
	go g.Run(ctx)
	log.wait(t, hookAlert("pre-rebase", "removed"))
	// A second Run at the same time fails.
	time.Sleep(20 * time.Millisecond)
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
	time.Sleep(500 * time.Millisecond)
	if a := log.take(); len(a) != 0 {
		t.Fatalf("alerts for normal Git use: %+v", a)
	}

	git(t, wt, "config", "core.sshCommand", "ssh -i /tmp/key")
	log.wait(t, configAlert("core.sshcommand"))
	os.WriteFile(filepath.Join(info.CommonDir, "hooks", "post-commit"), []byte("#!/bin/sh\nevil\n"), 0o755)
	log.wait(t, hookAlert("post-commit", "removed"))
}
