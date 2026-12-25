package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// guardSandbox adds a sandbox with three alerts, the newest first.
func guardSandbox(h *harness, state api.SandboxState) *api.Sandbox {
	at := time.Now().Add(-time.Minute)
	al := func(id, kind, action, path, msg string) api.GuardAlert {
		return api.GuardAlert{Id: id, SandboxId: "0123456789ab", Sandbox: "web", Kind: kind, Action: action, Path: &path, Message: msg, State: "open", FirstAt: at, LastAt: at, Count: 1}
	}
	hook := al("g-00000001", "git-hook-restored", "removed", "/repo/.git/hooks/pre-push", "Sandpit removed the hook.\x1b[2J")
	hook.Restorable, hook.Command, hook.Copy = true, ptr("sandpit guard restore g-00000001"), ptr("/state/guard/g-00000001/copy")
	cfg := al("g-00000002", "git-config", "found", "/repo/.git/config", "The Git config has a new value.")
	cfg.Key, cfg.Command = ptr("core.fsmonitor"), ptr("git config --file /repo/.git/config --unset-all core.fsmonitor")
	file := al("g-00000003", "host-file", "found", "/repo/.vscode/tasks.json", "/repo/.vscode/tasks.json changed.")
	file.Restorable, file.Parts, file.Command = true, &[]string{`task "build"`}, ptr("sandpit guard restore g-00000003")
	h.srv.GuardAlerts = []api.GuardAlert{hook, cfg, file}
	h.srv.GuardDiffs = map[string]string{"g-00000003": "@@ -1 +1 @@\n-make\n+evil\x1b[2J\n"}
	return h.srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "web", Agent: "shell", Mode: api.Direct, State: state, Workspace: ptr("/repo"),
		Guard: &api.GuardInfo{Open: 3, Alerts: h.srv.GuardAlerts}})
}

func TestGuardCommands(t *testing.T) {
	h := newHarness(t)
	guardSandbox(h, api.SandboxStateStopped)

	h.mustRun(0, "guard", "ls")
	for _, want := range []string{"g-00000001", "removed", "/repo/.git/hooks/pre-push", "core.fsmonitor in /repo/.git/config", `/repo/.vscode/tasks.json (task "build")`} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("ls has no %q:\n%s", want, h.out())
		}
	}
	h.mustRun(0, "guard", "ls", "-q", "web")
	if h.out() != "g-00000001\ng-00000002\ng-00000003\n" {
		t.Errorf("ls -q = %q", h.out())
	}
	h.mustRun(125, "guard", "ls", "none")

	h.mustRun(0, "guard", "show", "g-00000003")
	if out := h.out(); !strings.Contains(out, "+evil\\x1b[2J") || strings.Contains(out, "\x1b") || !strings.Contains(out, "sandpit guard restore g-00000003") {
		t.Errorf("show:\n%q", out)
	}

	h.mustRun(0, "guard", "restore", "g-00000001")
	if !strings.Contains(h.out(), "Restored /repo/.git/hooks/pre-push.") {
		t.Errorf("restore = %q", h.out())
	}
	// One error does not stop the others.
	if code := h.run("guard", "restore", "g-00000002", "g-00000003"); code == 0 || !strings.Contains(h.errs(), "no copy") || !strings.Contains(h.out(), "tasks.json") {
		t.Errorf("exit %d, %q %q", code, h.out(), h.errs())
	}
	h.mustRun(0, "guard", "accept", "web")
	if h.srv.GuardAlerts[1].State != "accepted" || h.srv.GuardAlerts[0].State != "restored" {
		t.Errorf("alerts after accept: %+v", h.srv.GuardAlerts)
	}
	h.mustRun(0, "guard", "ls")
	if !strings.Contains(h.errs(), "There is no alert.") {
		t.Errorf("ls = %q %q", h.out(), h.errs())
	}
	h.mustRun(0, "guard", "ls", "--all", "--format", "json")
	var list []api.GuardAlert
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 3 {
		t.Errorf("ls --format json: %v %s", err, h.out())
	}
	h.mustRun(0, "guard", "rm", "g-00000002")
	h.mustRun(125, "guard", "show", "g-00000002")
	h.mustRun(125, "guard", "restore")
}

// The alerts of a session are at the end of attach and stop, one time, and in
// ls and inspect as long as they are open.
func TestGuardNotes(t *testing.T) {
	h := newHarness(t)
	guardSandbox(h, api.SandboxStateRunning)
	h.srv.NewGuardAlerts = []string{"g-00000001", "g-00000002", "g-00000003"}

	h.mustRun(0, "attach", "web")
	for _, want := range []string{
		"To put it back, run: sandpit guard restore g-00000001",
		"To remove the value, run: git config --file /repo/.git/config --unset-all core.fsmonitor",
		"To see the change, run: sandpit guard show g-00000003",
		"sandpit guard accept web",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("attach has no %q:\n%s", want, h.errs())
		}
	}
	if strings.Contains(h.errs(), "\x1b") {
		t.Errorf("a control character reaches the terminal: %q", h.errs())
	}
	h.mustRun(0, "ls")
	if !strings.Contains(h.out(), "ALERTS") {
		t.Errorf("ls:\n%s", h.out())
	}
	h.mustRun(0, "inspect", "web")
	if n := strings.Count(h.out(), "Alert:"); n != 3 {
		t.Errorf("inspect has %d alerts:\n%s", n, h.out())
	}
	h.srv.NewGuardAlerts = []string{"g-00000001"}
	h.mustRun(0, "stop", "web")
	if !strings.Contains(h.errs(), "g-00000001") || strings.Contains(h.errs(), "g-00000002") {
		t.Errorf("stop: %q", h.errs())
	}
	if h.out() != "web\n" {
		t.Errorf("stop prints %q", h.out())
	}
}
