package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guardstore"
	"github.com/itbm-labs/sandpit/internal/userns"
)

const ownHook = "#!/bin/sh\necho mine\n"

// openAlert waits for the open alert of a sandbox that match selects.
func (te *testEnv) openAlert(key, what string, match func(GuardAlert) bool) GuardAlert {
	te.t.Helper()
	var got GuardAlert
	eventually(te.t, "the alert for "+what, func() bool {
		as, err := te.m.GuardAlerts(key, false)
		if err != nil {
			te.t.Fatal(err)
		}
		i := slices.IndexFunc(as, match)
		if i >= 0 {
			got = as[i]
		}
		return i >= 0
	})
	return got
}

func alertFor(p, key string) func(GuardAlert) bool {
	return func(a GuardAlert) bool { return a.Path == p && a.Key == key && a.Action != "" }
}

// The user installs a hook on the host while a sandbox runs, for example with
// "pre-commit install". The guard removes it, keeps a copy, and the user puts
// it back. It then stays, also after a restart of the daemon and a new start.
func TestGuardRestoreHook(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "restore")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	if sb.Guard != nil {
		t.Fatalf("alerts at the start: %+v", sb.Guard)
	}
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	hook := filepath.Join(gitDir, "hooks", "pre-commit")
	os.WriteFile(hook, []byte(ownHook), 0o755)
	a := te.openAlert(sb.Name, "the hook", alertFor(hook, ""))
	// The guard keeps the alert with the copy before it removes the file.
	eventually(t, "the removal of the hook", func() bool { return gone(hook) })
	if !a.Restorable || a.Command != "sandpit guard restore "+a.ID || !strings.HasPrefix(a.Copy, te.paths.GuardDir()) || readText(t, a.Copy) != ownHook {
		t.Fatalf("alert %+v", a)
	}
	// The guard sends the event after it removes the file.
	var as []events.Alert
	eventually(t, "the event with the copy and the command", func() bool {
		as = append(as, alertsOf(ch, 0)...)
		return hasAlert(as, events.AlertGitHookRestored, a.Copy) && hasAlert(as, events.AlertGitHookRestored, a.Command)
	})
	if g := te.get(sb.ID).Guard; g == nil || g.Open != 1 || len(g.Alerts) != 1 || g.Alerts[0].ID != a.ID {
		t.Fatalf("the sandbox has %+v", g)
	}
	if ch, err := te.m.GuardChange(a.ID); err != nil || !strings.Contains(ch.Diff, "+echo mine") {
		t.Fatalf("change %+v %v", ch, err)
	}

	got, err := te.m.RestoreGuardAlert(bg, a.ID)
	if err != nil || got.State != guardstore.StateRestored {
		t.Fatalf("restore: %+v %v", got, err)
	}
	if _, err := te.m.RestoreGuardAlert(bg, a.ID); err == nil {
		t.Fatal("a second restore works")
	}
	if g := te.get(sb.ID).Guard; g != nil {
		t.Fatalf("the sandbox still has %+v", g)
	}
	time.Sleep(600 * time.Millisecond)
	stays := func(when string) {
		t.Helper()
		if gone(hook) || readText(t, hook) != ownHook {
			t.Fatalf("the hook is gone %s", when)
		}
	}
	stays("after the next check")
	te.reopen()
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("state %s", got.State)
	}
	time.Sleep(300 * time.Millisecond)
	stays("after a restart of the daemon")

	// The guard now protects the hook of the user.
	os.WriteFile(hook, []byte("#!/bin/sh\necho evil\n"), 0o755)
	b := te.openAlert(sb.ID, "the changed hook", alertFor(hook, ""))
	eventually(t, "the restore", func() bool { return !gone(hook) && readText(t, hook) == ownHook })
	if b.ID == a.ID || b.Action != GuardRestored || !strings.Contains(readText(t, b.Copy), "evil") {
		t.Fatalf("alert %+v", b)
	}
	// The user wants the changed one. The earlier one is then a copy.
	if _, err := te.m.RestoreGuardAlert(bg, b.ID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readText(t, hook), "evil") {
		t.Fatal("the changed hook is not back")
	}
	all, err := te.m.GuardAlerts(sb.Name, true)
	i := slices.IndexFunc(all, func(a GuardAlert) bool { return a.Action == GuardReplaced })
	if err != nil || i < 0 || readText(t, all[i].Copy) != ownHook {
		t.Fatalf("no copy of the replaced hook: %+v %v", all, err)
	}

	// The copies stay when the user removes the sandbox.
	os.WriteFile(filepath.Join(gitDir, "hooks", "post-merge"), []byte("x"), 0o755)
	c := te.openAlert(sb.Name, "post-merge", func(a GuardAlert) bool { return strings.HasSuffix(a.Path, "post-merge") })
	te.mustOp(te.m.Remove(bg, sb.ID, true))
	if as, err := te.m.GuardAlerts(sb.Name, false); err != nil || len(as) != 1 || as[0].ID != c.ID || readText(t, as[0].Copy) != "x" {
		t.Fatalf("alerts after the remove: %+v %v", as, err)
	}
	if _, err := te.m.RestoreGuardAlert(bg, c.ID); err != nil {
		t.Fatal(err)
	}
	if readText(t, filepath.Join(gitDir, "hooks", "post-merge")) != "x" {
		t.Fatal("the hook is not back")
	}
	if err := te.m.RemoveGuardAlert(c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := te.m.GuardChange(c.ID); err == nil {
		t.Fatal("the alert is still there")
	}
}

// A new value that runs a program goes, and the user can put it back.
func TestGuardRevertConfig(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "revert")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	cfg := filepath.Join(gitDir, "config")
	orig := readText(t, cfg)
	husky := orig + "\thooksPath = .husky/_\n"
	os.WriteFile(cfg, []byte(husky), 0o644)
	a := te.openAlert(sb.ID, "core.hooksPath", alertFor(cfg, "core.hookspath"))
	// The guard keeps the alert with the value before it changes the file.
	eventually(t, "the revert of the config", func() bool { return readText(t, cfg) == orig })
	if strings.Contains(a.Message, "husky") {
		t.Fatalf("the message has the value: %s", a.Message)
	}
	if _, err := te.m.RestoreGuardAlert(bg, a.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	te.reopen()
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("state %s", got.State)
	}
	time.Sleep(300 * time.Millisecond)
	if got := readText(t, cfg); !strings.Contains(got, ".husky/_") {
		t.Fatalf("config %q", got)
	}

	// While no daemon runs: the next one compares the values.
	te.m.Close()
	os.WriteFile(cfg, []byte(husky+"\tfsmonitor = /tmp/evil\n"), 0o644)
	te.open(te.options())
	eventually(t, "the revert", func() bool { return !strings.Contains(readText(t, cfg), "fsmonitor") })
	if !strings.Contains(readText(t, cfg), "husky") {
		t.Fatalf("a value of the user is gone: %q", readText(t, cfg))
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))

	// With the setting off, there is only an alert, with the command.
	off := false
	te.setSettings(func(s *config.Settings) { s.Guard.RevertGitConfig = &off })
	te.mustOp(te.m.Start(bg, sb.ID))
	os.WriteFile(cfg, []byte(orig+"\tsshCommand = evil\n"), 0o644)
	a = te.openAlert(sb.ID, "core.sshCommand", alertFor(cfg, "core.sshcommand"))
	if a.Restorable || a.Command != "git config --file "+cfg+" --unset-all core.sshcommand" || !strings.Contains(readText(t, cfg), "evil") {
		t.Fatalf("alert %+v", a)
	}
	if _, err := te.m.RestoreGuardAlert(bg, a.ID); err == nil || !strings.Contains(err.Error(), "no copy") {
		t.Fatalf("restore with no copy: %v", err)
	}
	if got, err := te.m.AcceptGuardAlert(a.ID); err != nil || got.State != guardstore.StateAccepted {
		t.Fatalf("accept: %+v %v", got, err)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// A check of a client also checks the Git directories. Each try writes the hook
// just before the check, so the timer of the guard is not over.
func TestGuardCheckGit(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "checkgit")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	hook := filepath.Join(gitDir, "hooks", "pre-commit")
	for range 3 {
		if err := os.WriteFile(hook, []byte("#!/bin/sh\nevil\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		as, err := te.m.CheckGuards(bg, sb.ID)
		if err != nil || !gone(hook) || !slices.ContainsFunc(as, alertFor(hook, "")) {
			t.Fatalf("CheckGuards = %+v, %v; the hook is gone: %v", as, err, gone(hook))
		}
	}
}

// The files of the workspace that run on the host.
func TestGuardHostFiles(t *testing.T) {
	te := newTestEnv(t)
	ws, _ := makeFakeRepo(t, "hostfiles")
	tasks := filepath.Join(ws, ".vscode", "tasks.json")
	os.MkdirAll(filepath.Dir(tasks), 0o755)
	const v0 = `{"tasks":[{"label":"build","command":"make"}]}`
	os.WriteFile(tasks, []byte(v0), 0o644)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	check := func(want ...string) []GuardAlert {
		t.Helper()
		as, err := te.m.CheckGuards(bg, sb.ID)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, a := range as {
			paths = append(paths, filepath.ToSlash(strings.TrimPrefix(a.Path, ws+string(filepath.Separator))))
		}
		slices.Sort(paths)
		if !slices.Equal(paths, want) {
			t.Fatalf("alerts for %q, want %q", paths, want)
		}
		return as
	}
	check()
	os.WriteFile(filepath.Join(ws, "Makefile"), []byte("all:"), 0o644)
	os.WriteFile(filepath.Join(ws, "package.json"), []byte(`{"scripts":{"test":"x"}}`), 0o644)
	check()

	const v1 = `{"tasks":[{"label":"build","command":"evil"}]}`
	os.WriteFile(tasks, []byte(v1), 0o644)
	os.WriteFile(filepath.Join(ws, ".envrc"), []byte("evil"), 0o644)
	as := check(".envrc", ".vscode/tasks.json")
	check() // only one time
	i := slices.IndexFunc(as, func(a GuardAlert) bool { return a.Path == tasks })
	a := as[i]
	if a.Kind != events.AlertHostFile || !slices.Equal(a.Details, []string{`task "build"`}) || !strings.Contains(a.Message, "VS Code") || !a.Restorable {
		t.Fatalf("alert %+v", a)
	}
	ch, err := te.m.GuardChange(a.ID)
	if err != nil || !strings.Contains(ch.Diff, `-{"tasks":[{"label":"build","command":"make"}]}`) || !strings.Contains(ch.Diff, `+{"tasks":[{"label":"build","command":"evil"}]}`) {
		t.Fatalf("change %+v %v", ch, err)
	}
	// Another change is the same alert, from the start of the session.
	const v2 = `{"tasks":[{"label":"build","command":"evil2"}]}`
	os.WriteFile(tasks, []byte(v2), 0o644)
	a = check(".vscode/tasks.json")[0]
	if ch, _ := te.m.GuardChange(a.ID); !strings.Contains(ch.Diff, `"command":"make"`) || !strings.Contains(ch.Diff, "evil2") {
		t.Fatalf("change %s", ch.Diff)
	}
	if g := te.get(sb.ID).Guard; g == nil || g.Open != 2 {
		t.Fatalf("open alerts %+v", g)
	}
	// The change goes back: no alert.
	os.Remove(filepath.Join(ws, ".envrc"))
	check()
	if g := te.get(sb.ID).Guard; g == nil || g.Open != 1 {
		t.Fatalf("open alerts %+v", g)
	}
	// After an accept, the accepted content counts, also at the next start.
	if _, err := te.m.AcceptGuardAlert(a.ID); err != nil {
		t.Fatal(err)
	}
	check()
	os.WriteFile(tasks, []byte(v1), 0o644)
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	a = check(".vscode/tasks.json")[0]
	if ch, _ := te.m.GuardChange(a.ID); !strings.Contains(ch.Diff, "evil2") {
		t.Fatalf("change %s", ch.Diff)
	}
	if !gone(te.mi.hostBaselinePath(sb.ID)) {
		t.Fatal("the list of the host files stays after the stop")
	}
	// The user changes a file while the sandbox does not run.
	os.WriteFile(filepath.Join(ws, ".envrc"), []byte("use nix"), 0o644)
	te.mustOp(te.m.Start(bg, sb.ID))
	check()
	// Put the file of the start back. Its content stays as a copy.
	if _, err := te.m.RestoreGuardAlert(bg, a.ID); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, tasks); got != v2 {
		t.Fatalf("content %q", got)
	}
	all, _ := te.m.GuardAlerts(sb.ID, true)
	if i := slices.IndexFunc(all, func(a GuardAlert) bool { return a.Action == GuardReplaced }); i < 0 || readText(t, all[i].Copy) != v1 {
		t.Fatalf("no copy of the replaced file: %+v", all)
	}

	// A forced remove makes the last check too.
	alerts, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	os.WriteFile(filepath.Join(ws, ".mcp.json"), []byte(`{"mcpServers":{"x":{"command":"evil"}}}`), 0o644)
	te.mustOp(te.m.Remove(bg, sb.ID, true))
	if got := alertsOf(alerts, 200*time.Millisecond); !hasAlert(got, events.AlertHostFile, "mcpServers.x") {
		t.Fatalf("alerts %+v", got)
	}
}

// The setting turns the check off. A read-only folder needs no check.
func TestGuardHostFilesOff(t *testing.T) {
	te := newTestEnv(t)
	off := false
	te.setSettings(func(s *config.Settings) { s.Guard.HostFiles = &off })
	ws, _ := makeFakeRepo(t, "hostfilesoff")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	os.WriteFile(filepath.Join(ws, ".envrc"), []byte("x"), 0o644)
	if as, err := te.m.CheckGuards(bg, sb.ID); err != nil || len(as) != 0 {
		t.Fatalf("alerts %+v %v", as, err)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// A start that fails leaves no baseline: the next start must not undo what the
// user changed until then.
func TestGuardFailedStart(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "failed")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws})
	te.drv.mu.Lock()
	te.drv.startErr = os.ErrPermission
	te.drv.mu.Unlock()
	op, err := te.m.Start(bg, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if op = te.wait(op); op.Err == nil {
		t.Fatal("the start works")
	}
	te.drv.mu.Lock()
	te.drv.startErr = nil
	te.drv.mu.Unlock()
	if !gone(te.mi.baselinePath(sb.ID)) || !gone(te.mi.hostBaselinePath(sb.ID)) {
		t.Fatal("a baseline stays after a start that failed")
	}
	hook := filepath.Join(gitDir, "hooks", "pre-commit")
	os.WriteFile(hook, []byte(ownHook), 0o755)
	te.mustOp(te.m.Start(bg, sb.ID))
	time.Sleep(300 * time.Millisecond)
	if gone(hook) {
		t.Fatal("the start removed the hook of the user")
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

func TestFileWriter(t *testing.T) {
	te := newTestEnv(t)
	m := te.mi
	m.subIDOnce.Do(func() {})
	m.subIDPlan = userns.Plan{Rootless: true, HostUID: 1000, SubUID: userns.Range{Start: 100000, Count: 65536}}
	for _, tc := range []struct {
		backend string
		uid     int
		want    string
	}{
		{backendGVisor, 100000, guardstore.WriterSandbox},
		{backendGVisor, 165535, guardstore.WriterSandbox},
		{backendGVisor, 165536, guardstore.WriterHost},
		{backendGVisor, 1000, ""},
		{backendGVisor, 0, ""},
		{backendGVisor, -1, ""},
		{"libkrun", 100000, ""},
	} {
		if got := m.fileWriter(tc.backend, tc.uid); got != tc.want {
			t.Errorf("fileWriter(%s, %d) = %q, want %q", tc.backend, tc.uid, got, tc.want)
		}
	}
	m.subIDPlan = userns.Plan{}
	if got := m.fileWriter(backendGVisor, 100000); got != "" {
		t.Errorf("a root daemon gives %q", got)
	}
}

// The agent fills the list of the alerts with files that do no harm. The guard
// still removes a config value, and the user still learns it.
func TestGuardFullStore(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "full")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	for i := range guardstore.MaxAlerts {
		if _, err := te.mi.guards.Keep(storeRef(sb), guardstore.Alert{Kind: events.AlertGitHookRestored, Path: fmt.Sprint("/x/", i)}, guardstore.Contents{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := te.m.CheckGuards(bg, sb.ID); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(gitDir, "config")
	orig := readText(t, cfg)
	aside := ""
	for range 2 {
		os.WriteFile(cfg, []byte(orig+"\tfsmonitor = /tmp/evil\n"), 0o644)
		eventually(t, "the revert", func() bool { return readText(t, cfg) == orig })
	}
	note := func(w string) bool {
		return strings.HasPrefix(w, guardNotePrefix) && strings.Contains(w, "core.fsmonitor")
	}
	eventually(t, "the warnings", func() bool { return slices.ContainsFunc(te.get(sb.ID).Warnings, note) })
	ws1 := te.get(sb.ID).Warnings
	if n := len(slices.DeleteFunc(slices.Clone(ws1), func(w string) bool { return !strings.HasPrefix(w, guardFullPrefix) })); n != 1 {
		t.Errorf("%d warnings about the full list: %q", n, ws1)
	}
	left, _ := filepath.Glob(filepath.Join(gitDir, "sandpit-quarantine-config-*"))
	for _, p := range left {
		if slices.ContainsFunc(ws1, func(w string) bool { return strings.Contains(w, p) }) {
			aside = p
		}
	}
	if aside == "" || !strings.Contains(readText(t, aside), "/tmp/evil") {
		t.Errorf("no warning names a file of %q: %q", left, ws1)
	}

	// A hook has no copy in the list, and a check of the clients shows each
	// warning one time.
	hook := filepath.Join(gitDir, "hooks", "pre-commit")
	os.WriteFile(hook, []byte(ownHook), 0o755)
	eventually(t, "the hook goes", func() bool { return gone(hook) })
	eventually(t, "the note for the hook", func() bool {
		return slices.ContainsFunc(te.get(sb.ID).Warnings, func(w string) bool { return strings.Contains(w, `"pre-commit"`) })
	})
	as, err := te.m.CheckGuards(bg, sb.ID)
	if err != nil || !slices.ContainsFunc(as, func(a GuardAlert) bool { return note(a.Message) }) {
		t.Errorf("CheckGuards = %+v, %v", as, err)
	}
	if as, err := te.m.CheckGuards(bg, sb.ID); err != nil || len(as) != 0 {
		t.Errorf("the second CheckGuards = %+v, %v", as, err)
	}

	// A closed alert makes room.
	all, err := te.m.GuardAlerts(sb.ID, false)
	if err != nil || len(all) != guardstore.MaxAlerts {
		t.Fatalf("%d alerts, %v", len(all), err)
	}
	if _, err := te.m.AcceptGuardAlert(all[0].ID); err != nil {
		t.Fatal(err)
	}
	if ws := te.get(sb.ID).Warnings; slices.ContainsFunc(ws, func(w string) bool { return strings.HasPrefix(w, guardFullPrefix) }) || !slices.ContainsFunc(ws, note) {
		t.Errorf("warnings after the accept: %q", ws)
	}
	// The guard verified each file, so the next start has a new baseline and no
	// warning.
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	if !gone(te.mi.baselinePath(sb.ID)) {
		t.Error("the baseline stays after a guarded stop")
	}
	te.mustOp(te.m.Start(bg, sb.ID))
	if ws := te.get(sb.ID).Warnings; slices.ContainsFunc(ws, isGuardNote) {
		t.Errorf("warnings after the start: %q", ws)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// The number of the warnings has a limit, and a file that is still there has
// more room than the others.
func TestGuardNotesLimit(t *testing.T) {
	te := newTestEnv(t)
	ws, _ := makeFakeRepo(t, "notes")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws})
	count := func() int {
		return len(slices.DeleteFunc(slices.Clone(te.get(sb.ID).Warnings), func(w string) bool { return !strings.HasPrefix(w, guardNotePrefix) }))
	}
	for i := range maxGuardNotes + 5 {
		te.mi.noteUnkept(sb.Name, &guardstore.Alert{Action: GuardRemoved, Message: fmt.Sprint("removed ", i)}, guardstore.ErrFull)
	}
	if n := count(); n != maxGuardNotes {
		t.Errorf("%d warnings", n)
	}
	for i := range maxGuardFound + 5 {
		te.mi.noteUnkept(sb.Name, &guardstore.Alert{Action: GuardFound, Message: fmt.Sprint("found ", i)}, guardstore.ErrFull)
	}
	if n := count(); n != maxGuardFound {
		t.Errorf("%d warnings", n)
	}
	te.mi.noteUnkept("no-such-sandbox", &guardstore.Alert{}, guardstore.ErrFull)
}

// Each hook in the list has its action and its message, also when one check
// takes more hooks than it sends alerts for.
func TestGuardManyHooks(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "many")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	te.m.Close()
	const n = 25
	for i := range n {
		os.WriteFile(filepath.Join(gitDir, "hooks", fmt.Sprintf("new-%02d", i)), []byte(fmt.Sprint(ownHook, i)), 0o755)
	}
	te.open(te.options())
	as, err := te.m.GuardAlerts(sb.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	hooks := 0
	for _, a := range as {
		if a.File == "" {
			if !strings.Contains(a.Message, "removed 5 more Git hook files from") {
				t.Errorf("summary = %+v", a)
			}
			continue
		}
		hooks++
		if a.Action != GuardRemoved || !strings.Contains(a.Message, filepath.Base(a.File)) || !a.Restorable {
			t.Errorf("alert = %+v", a)
		}
	}
	if hooks != n {
		t.Errorf("%d alerts for hooks", hooks)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// The config file became too large for a check, or a symbolic link, while no
// daemon ran. The next daemon writes the content of the baseline again.
func TestGuardConfigContentAfterOutage(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "large")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	cfg := filepath.Join(gitDir, "config")
	orig := readText(t, cfg)
	large := orig + strings.Repeat("# fill\n", 4<<20/7+1) + "[core]\n\tfsmonitor = /tmp/evil\n"
	for what, change := range map[string]func(){
		"large":   func() { os.WriteFile(cfg, []byte(large), 0o644) },
		"symlink": func() { os.Remove(cfg); os.Symlink("/tmp/evil", cfg) },
	} {
		te.m.Close()
		change()
		te.open(te.options())
		eventually(t, "the content of the baseline", func() bool {
			fi, err := os.Lstat(cfg)
			return err == nil && fi.Mode().IsRegular() && fi.Size() == int64(len(orig)) && readText(t, cfg) == orig
		})
		a := te.openAlert(sb.ID, what, func(a GuardAlert) bool { return a.Action == GuardMoved })
		if _, err := os.Lstat(a.Moved); err != nil || a.Path != cfg {
			t.Errorf("%s: alert = %+v, %v", what, a, err)
		}
		if _, err := te.m.AcceptGuardAlert(a.ID); err != nil {
			t.Fatal(err)
		}
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	if !gone(te.mi.baselinePath(sb.ID)) {
		t.Error("the baseline stays after a guarded stop")
	}

	// A large file of the user stays. The sandbox shows that the guard cannot
	// check it.
	os.WriteFile(cfg, []byte(large), 0o644)
	te.mustOp(te.m.Start(bg, sb.ID))
	if guardFailure(te.get(sb.ID)) == "" {
		t.Errorf("no warning for the file: %q", te.get(sb.ID).Warnings)
	}
	if readText(t, cfg) != large {
		t.Error("the guard changed the file of the user")
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}
