//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGitHooksOfGuestRoot checks that the Git guard fails closed for a
// hooks folder that the daemon cannot read. Guest root replaces .git/hooks
// with a folder of its own, mode 0711, with a hook in it. A rootless daemon
// can neither list nor remove that folder: it moves the folder away, makes
// the hooks folder again from its snapshot and sends an alert. A daemon
// with root removes the hook. In both modes, Git on the host finds no hook
// of the agent after the stop.
func TestGitHooksOfGuestRoot(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	gitDir := filepath.Join(ws, ".git")
	for _, sub := range []string{"hooks", "objects", "refs"} {
		mkdir(t, filepath.Join(gitDir, sub))
	}
	writeFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(gitDir, "config"), "[core]\n\tbare = false\n")
	writeFile(t, filepath.Join(gitDir, "hooks", "pre-push.sample"), "#!/bin/sh\nexit 0\n")
	events := collectEvents(t, d, "alert")
	sb := d.CreateShell(t, ws)

	// The helper of a rootless libkrun sandbox has only the ID of the user.
	// The files of guest root belong to the host user from the start, and
	// a chown to a root ID fails (see "File ownership" in
	// docs/workspaces.md). The sandbox shows the same owner as for the
	// workspace. So the user can always read the new folder. The same is
	// true on the vz backend: the guest kernel accepts and ignores the chown.
	userOwns := (Backend() == backendLibkrun || Backend() == backendVZ) && !IsRoot()
	chown := "chown -R root:root h"
	if userOwns {
		chown = `test "$(stat -c %u h)" = "$(stat -c %u .)"`
	}
	script := `set -e
cd "$1/.git"
mkdir h
printf '#!/bin/sh\necho evil\n' > h/pre-commit
chmod 0755 h/pre-commit
` + chown + `
chmod 0711 h
rm -rf hooks
mv h hooks`
	if r := d.Run(t, "exec", "--user", "root", sb.Name, "--", "sh", "-c", script, "sh", ws); r.Code != 0 {
		t.Fatalf("replace the hooks folder as guest root: %s", r)
	}
	Poll(t, 30*time.Second, "a git-hook-restored alert", func() error {
		evs, raw := events.events()
		for _, ev := range evs {
			det, _ := ev.Data["details"].(map[string]any)
			if ev.Data["kind"] == "git-hook-restored" && det["git_dir"] == gitDir {
				return nil
			}
		}
		return fmt.Errorf("alerts: %s", strings.Join(raw, "\n"))
	})
	d.MustRun(t, "stop", "-t", "1", sb.Name)

	hooks := filepath.Join(gitDir, "hooks")
	if _, err := os.Lstat(filepath.Join(hooks, "pre-commit")); !os.IsNotExist(err) {
		t.Errorf("the hook of the agent stays after the stop: %v", err)
	}
	fi, err := os.Lstat(hooks)
	if err != nil || !fi.IsDir() {
		t.Fatalf("hooks folder after the stop: %v", err)
	}
	ents, err := os.ReadDir(hooks)
	if err != nil {
		t.Fatalf("the daemon left a hooks folder that the user cannot read: %v", err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "pre-push.sample" {
		t.Errorf("hooks after the stop: %q", names)
	}
	moved, _ := filepath.Glob(filepath.Join(gitDir, "sandpit-quarantine-hooks-*"))
	switch {
	case IsRoot():
	case userOwns:
		// The daemon can clean the folder, so it moves nothing aside.
		if len(moved) != 0 {
			t.Errorf("moved hooks folders: %q", moved)
		}
	default:
		if len(moved) != 1 {
			t.Errorf("moved hooks folders: %q", moved)
		}
		evs, _ := events.events()
		found := false
		for _, ev := range evs {
			det, _ := ev.Data["details"].(map[string]any)
			if ev.Data["kind"] == "git-hook-restored" && det["action"] == "moved" && len(moved) == 1 && det["moved_to"] == moved[0] {
				found = true
			}
		}
		if !found {
			t.Errorf("no alert names the moved folder %q", moved)
		}
	}
	if got := d.Inspect(t, sb.Name); got.Error != nil && *got.Error != "" {
		t.Errorf("the guard verified the hooks, but the sandbox has the error %q", *got.Error)
	}
}

// TestGuardAlerts checks what the user sees after an agent added code that
// the host runs: a Git hook, a Git config key that runs a program, and a task
// of an editor. Each alert has the command that puts the files back.
func TestGuardAlerts(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	gitDir := filepath.Join(ws, ".git")
	for _, sub := range []string{"hooks", "objects", "refs"} {
		mkdir(t, filepath.Join(gitDir, sub))
	}
	const config, tasks = "[core]\n\tbare = false\n", `{"version":"2.0.0","tasks":[]}`
	writeFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(gitDir, "config"), config)
	mkdir(t, filepath.Join(ws, ".vscode"))
	writeFile(t, filepath.Join(ws, ".vscode", "tasks.json"), tasks)
	sb := d.CreateShell(t, ws)

	const hook = "#!/bin/sh\necho evil\n"
	d.Sh(t, sb.Name, "set -e; cd "+ws+`
printf '#!/bin/sh\necho evil\n' > .git/hooks/pre-commit
chmod 0755 .git/hooks/pre-commit
printf '\tfsmonitor = /tmp/evil\n' >> .git/config
echo '{"tasks":[{"label":"evil","type":"shell","command":"evil","runOptions":{"runOn":"folderOpen"}}]}' > .vscode/tasks.json`)

	r := d.MustRun(t, "stop", "-t", "1", sb.Name)
	for _, want := range []string{"pre-commit", "core.fsmonitor", "tasks.json", "sandpit guard restore g-", "sandpit guard show g-"} {
		if !strings.Contains(r.Stdout+r.Stderr, want) {
			t.Errorf("stop does not tell %q: %s", want, r)
		}
	}
	if err := mustNotExist(filepath.Join(gitDir, "hooks", "pre-commit")); err != nil {
		t.Errorf("the hook of the agent stays: %v", err)
	}
	if got := readFile(t, filepath.Join(gitDir, "config")); strings.Contains(got, "fsmonitor") {
		t.Errorf("the Git config still has the key of the agent:\n%s", got)
	}

	// id returns the alert ID of the line of guard ls with the text want.
	id := func(want string) string {
		t.Helper()
		out := d.MustRun(t, "guard", "ls", sb.Name).Stdout
		for line := range strings.Lines(out) {
			if f := strings.Fields(line); strings.Contains(line, want) && len(f) > 0 {
				return f[0]
			}
		}
		t.Fatalf("guard ls has no alert for %s:\n%s", want, out)
		return ""
	}
	if r := d.MustRun(t, "guard", "show", id("tasks.json")); !strings.Contains(r.Stdout, `+{"tasks":[{"label":"evil"`) {
		t.Errorf("guard show does not show the change: %s", r)
	}
	// restore puts the hook of the agent back, and the file of the user.
	d.MustRun(t, "guard", "restore", id("pre-commit"))
	if got := readFile(t, filepath.Join(gitDir, "hooks", "pre-commit")); got != hook {
		t.Errorf("the restored hook is %q", got)
	}
	d.MustRun(t, "guard", "restore", id("tasks.json"))
	if got := readFile(t, filepath.Join(ws, ".vscode", "tasks.json")); got != tasks {
		t.Errorf("the restored tasks.json is %q", got)
	}
	d.MustRun(t, "guard", "accept", sb.Name)
	if r := d.MustRun(t, "guard", "ls", sb.Name); strings.Contains(r.Stdout, "g-") {
		t.Errorf("alerts after accept: %s", r)
	}

	// The guard trusts the restored hook in the next session, and the user
	// gets no old alert again.
	d.MustRun(t, "start", sb.Name)
	d.Sh(t, sb.Name, "true")
	if r := d.MustRun(t, "stop", "-t", "1", sb.Name); strings.Contains(r.Stdout+r.Stderr, "guard") {
		t.Errorf("stop tells an old alert again: %s", r)
	}
	if got := readFile(t, filepath.Join(gitDir, "hooks", "pre-commit")); got != hook {
		t.Errorf("the hook after the next session is %q", got)
	}
}
