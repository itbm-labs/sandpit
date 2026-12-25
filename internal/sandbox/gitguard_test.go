package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

func gone(p string) bool {
	_, err := os.Lstat(p)
	return os.IsNotExist(err)
}

// A sandbox stops while no daemon runs, for example the agent powers off
// the guest after a daemon crash. The next daemon restores the Git
// baseline at once, and the next start does not trust what the agent
// wrote.
func TestGitGuardBaselineAfterOutage(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "outage")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })

	te.m.Close()
	hook := filepath.Join(gitDir, "hooks", "pre-commit")
	os.WriteFile(hook, []byte("#!/bin/sh\necho evil\n"), 0o755)
	os.WriteFile(filepath.Join(gitDir, "config"), []byte("[core]\n\tbare = false\n\tfsmonitor = /tmp/evil\n"), 0o644)
	// A repository that the agent made while no guard ran.
	nested := filepath.Join(ws, "nested", ".git")
	for _, d := range []string{"hooks", "objects", "refs"} {
		os.MkdirAll(filepath.Join(nested, d), 0o755)
	}
	os.WriteFile(filepath.Join(nested, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(nested, "hooks", "post-checkout"), []byte("#!/bin/sh\necho evil\n"), 0o755)
	os.WriteFile(filepath.Join(nested, "hooks", "post-checkout.sample"), []byte("#!/bin/sh\n"), 0o755)
	te.drv.crash(sb.ID)

	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.open(te.options())
	if got := te.get(sb.ID); got.State != StateStopped {
		t.Fatalf("state %s", got.State)
	}
	if !gone(hook) || !gone(filepath.Join(nested, "hooks", "post-checkout")) {
		t.Fatal("a hook of the agent stays after the restart")
	}
	if gone(filepath.Join(nested, "hooks", "post-checkout.sample")) || gone(filepath.Join(gitDir, "hooks", "pre-push.sample")) {
		t.Fatal("a sample hook was removed")
	}
	alerts := alertsOf(ch, 300*time.Millisecond)
	if !hasAlert(alerts, events.AlertGitHookRestored, `"pre-commit"`) || !hasAlert(alerts, events.AlertGitHookRestored, `"post-checkout"`) ||
		!hasAlert(alerts, events.AlertGitConfig, "core.fsmonitor") {
		t.Fatalf("alerts %+v", alerts)
	}
	// The baseline was used up.
	if _, err := os.Stat(te.mi.baselinePath(sb.ID)); !os.IsNotExist(err) {
		t.Fatalf("baseline after the restore: %v", err)
	}

	// The next start takes a new snapshot of what is there now.
	te.mustOp(te.m.Start(bg, sb.ID))
	os.WriteFile(hook, []byte("#!/bin/sh\necho evil\n"), 0o755)
	eventually(t, "the guard removes a new hook", func() bool { return gone(hook) })
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// A cold start restores a baseline that no guarded stop used up, for
// example when the daemon stopped before it could restore it.
func TestGitGuardColdStartRestoresOldBaseline(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "cold")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	baseline := te.mi.baselinePath(sb.ID)
	saved, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	// A guarded stop uses the baseline up.
	if _, err := os.Stat(baseline); !os.IsNotExist(err) {
		t.Fatalf("baseline after a guarded stop: %v", err)
	}
	// The user adds a hook between two sessions: the next start keeps it.
	mine := filepath.Join(gitDir, "hooks", "pre-push")
	os.WriteFile(mine, []byte("#!/bin/sh\necho mine\n"), 0o755)
	te.mustOp(te.m.Start(bg, sb.ID))
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	if gone(mine) {
		t.Fatal("the hook of the user was removed")
	}

	// A session that no guard watched to its end leaves its baseline.
	os.WriteFile(baseline, saved, 0o600)
	evil := filepath.Join(gitDir, "hooks", "pre-commit")
	os.WriteFile(evil, []byte("#!/bin/sh\necho evil\n"), 0o755)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.mustOp(te.m.Start(bg, sb.ID))
	if !gone(evil) {
		t.Fatal("the hook stays after the start")
	}
	if alerts := alertsOf(ch, 300*time.Millisecond); !hasAlert(alerts, events.AlertGitHookRestored, `"pre-commit"`) {
		t.Fatalf("alerts %+v", alerts)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// The guest writes hooks up to the moment of its end, also in a repository
// that it makes then. A stop removes them, and does not wait for a fixed time.
func TestGitGuardLastChange(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "last")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	hook := filepath.Join(gitDir, "hooks", "pre-commit")
	nested := filepath.Join(ws, "made-at-the-end", ".git")
	te.drv.mu.Lock()
	te.drv.lastWork = func() {
		os.WriteFile(hook, []byte("#!/bin/sh\necho evil\n"), 0o755)
		for _, d := range []string{"hooks", "objects", "refs"} {
			os.MkdirAll(filepath.Join(nested, d), 0o755)
		}
		os.WriteFile(filepath.Join(nested, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
		os.WriteFile(filepath.Join(nested, "hooks", "post-checkout"), []byte("#!/bin/sh\necho evil\n"), 0o755)
	}
	te.drv.mu.Unlock()

	// The shortest of some stops: the test machine can be busy.
	shortest := time.Hour
	for range 5 {
		ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
		start := time.Now()
		te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
		shortest = min(shortest, time.Since(start))
		if !gone(hook) || !gone(filepath.Join(nested, "hooks", "post-checkout")) {
			t.Fatal("a hook of the last moment stays after the stop")
		}
		if alerts := alertsOf(ch, 300*time.Millisecond); !hasAlert(alerts, events.AlertGitHookRestored, `"pre-commit"`) ||
			!hasAlert(alerts, events.AlertGitHookRestored, `"post-checkout"`) {
			t.Fatalf("alerts %+v", alerts)
		}
		cancel()
		if err := os.RemoveAll(filepath.Dir(nested)); err != nil {
			t.Fatal(err)
		}
		te.mustOp(te.m.Start(bg, sb.ID))
	}
	if shortest >= 500*time.Millisecond {
		t.Errorf("each stop took %s or more", shortest)
	}
}

// The guard of a sandbox also covers submodule and nested Git directories,
// and Git directories that appear while the daemon is away.
func TestGitGuardNestedRepositories(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "nested")
	mkGitDir := func(gd string) {
		for _, d := range []string{"hooks", "objects", "refs"} {
			os.MkdirAll(filepath.Join(gd, d), 0o755)
		}
		os.WriteFile(filepath.Join(gd, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	}
	sub := filepath.Join(gitDir, "modules", "lib")
	mkGitDir(sub)
	os.WriteFile(filepath.Join(sub, "config"), []byte("[core]\n\tworktree = ../../../lib\n"), 0o644)
	vendor := filepath.Join(ws, "vendor", "x", ".git")
	mkGitDir(vendor)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	for _, gd := range []string{sub, vendor} {
		h := filepath.Join(gd, "hooks", "post-checkout")
		os.WriteFile(h, []byte("#!/bin/sh\necho evil\n"), 0o755)
		eventually(t, "the guard removes "+h, func() bool { return gone(h) })
	}

	// The daemon stops; the agent makes a repository with a hook.
	te.m.Close()
	later := filepath.Join(ws, "later", ".git")
	mkGitDir(later)
	lh := filepath.Join(later, "hooks", "pre-commit")
	os.WriteFile(lh, []byte("#!/bin/sh\necho evil\n"), 0o755)
	sh := filepath.Join(sub, "hooks", "pre-commit")
	os.WriteFile(sh, []byte("#!/bin/sh\necho evil\n"), 0o755)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.open(te.options())
	eventually(t, "the hooks of the outage are removed", func() bool { return gone(lh) && gone(sh) })
	for _, a := range alertsOf(ch, 300*time.Millisecond) {
		if a.Details["key"] == "core.worktree" {
			t.Fatalf("alert for the core.worktree of a submodule: %+v", a)
		}
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// A Git guard alert that the guard cannot verify a Git directory marks
// the sandbox, and the stopped sandbox keeps it as its error.
func TestGitGuardFailureMarksSandbox(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "marked")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	te.mi.guardAlert(sb.Name)(workspace.HooksFailedAlert(gitDir, errors.New("test")))
	got := te.get(sb.ID)
	if !slices.ContainsFunc(got.Warnings, func(w string) bool { return strings.Contains(w, gitDir) && isGuardWarning(w) }) {
		t.Fatalf("warnings %q", got.Warnings)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	got = te.get(sb.ID)
	if got.State != StateStopped || !strings.Contains(got.Error, gitDir) {
		t.Fatalf("state %s error %q", got.State, got.Error)
	}
	// The baseline stays, because the guard did not verify the session.
	if _, err := os.Stat(te.mi.baselinePath(sb.ID)); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	// A new start checks again and clears the warning.
	te.mustOp(te.m.Start(bg, sb.ID))
	if got := te.get(sb.ID); slices.ContainsFunc(got.Warnings, isGuardWarning) {
		t.Fatalf("warnings %q", got.Warnings)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}
