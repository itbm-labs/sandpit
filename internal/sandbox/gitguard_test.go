package sandbox

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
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

// addHook writes a hook in the Git directory gitDir and returns its path.
func addHook(t *testing.T, gitDir, name, text string) string {
	t.Helper()
	h := filepath.Join(gitDir, "hooks", name)
	if err := os.WriteFile(h, []byte("#!/bin/sh\necho "+text+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

// editStateJSON changes the sandbox in the state file of the sandbox id. No
// manager is open.
func (te *testEnv) editStateJSON(id string, f func(sb map[string]any)) {
	te.t.Helper()
	p := filepath.Join(te.paths.SandboxDataDir(id), stateFileName)
	data, err := os.ReadFile(p)
	if err != nil {
		te.t.Fatal(err)
	}
	var all map[string]any
	if err := json.Unmarshal(data, &all); err != nil {
		te.t.Fatal(err)
	}
	f(all["sandbox"].(map[string]any))
	if data, err = json.Marshal(all); err != nil {
		te.t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		te.t.Fatal(err)
	}
}

// The mounts of an update wait while the sandbox runs. When the sandbox
// ends with no guard, the restore uses the mounts of the run: it does not
// touch the hooks of a repository that the sandbox never had, and it
// removes the hooks of the agent in a repository that the update takes
// away.
func TestGitGuardOutageWithWaitingMounts(t *testing.T) {
	for _, tc := range []struct {
		name string
		// edit changes the state file after the outage. start starts the
		// sandbox after the daemon.
		edit  func(sb map[string]any)
		start bool
	}{
		{name: "start of the daemon"},
		{
			// The driver plug-in of the sandbox was not available, so the
			// settings still wait at the next start.
			name: "start of the sandbox", start: true,
			edit: func(sb map[string]any) { sb["state"] = string(StateError) },
		},
		{
			// The daemon ended between the save of the new settings and
			// the restore.
			name: "end of the daemon before the restore", start: true,
			edit: func(sb map[string]any) {
				sb["state"] = string(StateStopped)
				maps.Copy(sb, sb["pending"].(map[string]any))
				delete(sb, "pending")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t)
			ws, gitDir := makeFakeRepo(t, "app")
			old, oldDir := makeFakeRepo(t, "old")
			other, otherDir := makeFakeRepo(t, "other")
			mine := addHook(t, otherDir, "pre-commit", "mine")
			sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Mounts: []backend.Mount{{Source: old, Destination: "/old"}}, Start: true})
			eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
			if _, err := te.m.Update(bg, sb.ID, UpdateRequest{
				AddMounts:    []backend.Mount{{Source: other, Destination: "/other"}},
				RemoveMounts: []string{"/old"},
			}); err != nil {
				t.Fatal(err)
			}
			ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
			defer cancel()
			te.m.Close()
			evil := []string{addHook(t, gitDir, "pre-commit", "evil"), addHook(t, oldDir, "pre-commit", "evil")}
			te.drv.crash(sb.ID)
			if tc.edit != nil {
				te.editStateJSON(sb.ID, tc.edit)
			}
			te.open(te.options())
			if tc.start {
				te.mustOp(te.m.Start(bg, sb.ID))
			}
			for _, h := range evil {
				if !gone(h) {
					t.Errorf("a hook of the agent stays: %s", h)
				}
			}
			if gone(mine) {
				t.Error("Sandpit removed a hook of the user")
			}
			alerts := alertsOf(ch, 100*time.Millisecond)
			if !hasAlert(alerts, events.AlertGitHookRestored, oldDir) || hasAlert(alerts, events.AlertGitHookRestored, otherDir) {
				t.Errorf("alerts %+v", alerts)
			}
		})
	}
}

// The restore keeps the baseline and tells the user when it cannot find a
// Git directory, for example on a disk that is not connected.
func TestGitGuardOutageWithMissingFolder(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "app")
	usb, usbDir := makeFakeRepo(t, "usb")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Mounts: []backend.Mount{{Source: usb, Destination: "/usb"}}, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	te.m.Close()
	evil := addHook(t, usbDir, "pre-commit", "evil")
	te.drv.crash(sb.ID)
	away := usb + "-away"
	if err := os.Rename(usb, away); err != nil {
		t.Fatal(err)
	}
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.open(te.options())
	if alerts := alertsOf(ch, 100*time.Millisecond); !hasAlert(alerts, events.AlertGitHookRestored, "cannot verify or restore the Git hooks folder "+filepath.Join(usbDir, "hooks")) {
		t.Errorf("alerts %+v", alerts)
	}
	if got := te.get(sb.ID); !slices.ContainsFunc(got.Warnings, isGuardWarning) {
		t.Errorf("warnings %q", got.Warnings)
	}
	// The disk is back: the next start restores its folder, and only that
	// one. The user can use the other repository in the meantime.
	mine := addHook(t, gitDir, "pre-commit", "mine")
	if err := os.Rename(away, usb); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Start(bg, sb.ID))
	if !gone(evil) {
		t.Error("the hook of the agent stays")
	}
	if gone(mine) {
		t.Error("Sandpit removed a hook of the user")
	}
}

// A Git directory that became a symbolic link gives one alert, and the
// restore does not follow the link.
func TestGitGuardOutageWithLink(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "app")
	_, outside := makeFakeRepo(t, "outside")
	mine := addHook(t, outside, "pre-commit", "mine")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	te.m.Close()
	if err := os.RemoveAll(gitDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, gitDir); err != nil {
		t.Fatal(err)
	}
	te.drv.crash(sb.ID)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.open(te.options())
	if alerts := alertsOf(ch, 100*time.Millisecond); len(alerts) != 1 || !strings.Contains(alerts[0].Message, "is now a symbolic link") {
		t.Errorf("alerts %+v", alerts)
	}
	if gone(mine) {
		t.Error("the restore followed the link")
	}
}

// A repository that the agent removed has no hooks, so the restore is
// complete.
func TestGitGuardOutageWithRemovedRepository(t *testing.T) {
	te := newTestEnv(t)
	ws, _ := makeFakeRepo(t, "app")
	nested := filepath.Join(ws, "vendor", ".git")
	for _, d := range []string{"hooks", "objects", "refs"} {
		os.MkdirAll(filepath.Join(nested, d), 0o755)
	}
	os.WriteFile(filepath.Join(nested, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	te.m.Close()
	if err := os.RemoveAll(filepath.Join(ws, "vendor")); err != nil {
		t.Fatal(err)
	}
	te.drv.crash(sb.ID)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.open(te.options())
	if alerts := alertsOf(ch, 100*time.Millisecond); len(alerts) != 0 {
		t.Errorf("alerts %+v", alerts)
	}
	if !gone(te.mi.baselinePath(sb.ID)) {
		t.Error("the baseline stays after a complete restore")
	}
}

// The baseline of an older daemon does not have the settings of its run. The
// daemon adds them before the settings of an update replace them.
func TestGitGuardOldBaseline(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "app")
	other, otherDir := makeFakeRepo(t, "other")
	mine := addHook(t, otherDir, "pre-commit", "mine")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	te.m.Close()
	file := te.mi.baselinePath(sb.ID)
	b, err := readBaseline(file)
	if err != nil {
		t.Fatal(err)
	}
	b.Run = nil
	data, _ := json.Marshal(b)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	te.open(te.options())
	if _, err := te.m.Update(bg, sb.ID, UpdateRequest{AddMounts: []backend.Mount{{Source: other, Destination: "/other"}}}); err != nil {
		t.Fatal(err)
	}
	if b, err = readBaseline(file); err != nil || b.Run == nil || len(b.Run.Mounts) != 1 {
		t.Fatalf("baseline %+v, %v", b, err)
	}
	te.m.Close()
	evil := addHook(t, gitDir, "pre-commit", "evil")
	te.drv.crash(sb.ID)
	te.open(te.options())
	if !gone(evil) || gone(mine) {
		t.Errorf("the hook of the agent is gone: %v, the hook of the user is gone: %v", gone(evil), gone(mine))
	}
}
