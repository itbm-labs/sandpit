//go:build desktope2e && linux

package e2e

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// screenStep is one screen of TestDesktopScreens.
type screenStep struct {
	route  string
	screen string
	// ready is a script expression that is true when the screen shows
	// its data.
	ready string
	// do is a script that runs after ready, for example a click.
	do string
	// wait runs after do.
	wait func()
	// shot is the name of the screenshot. Empty: no screenshot.
	shot string
}

// useDemo changes the CPU time and the memory of the demo sandbox for some
// time, so that the charts of the Overview tab have lines. The time is long
// only for the screenshots.
func useDemo(f *clienttest.Server) {
	const step = 500 * time.Millisecond
	steps := 4
	if os.Getenv(shotsEnv) != "" {
		steps = 180
	}
	for i := range steps {
		load := 0.6 + 0.5*math.Sin(float64(i)/9) + 0.4*math.Sin(float64(i)/3.5)
		f.Lock()
		f.CPUUsage[idClaude] += int64(max(load, 0.05) * float64(step))
		f.Sandboxes[idClaude].MemoryUsageBytes = ptr(int64(1536+600*math.Sin(float64(i)/40)) << 20)
		f.Unlock()
		time.Sleep(step)
	}
}

// TestDesktopScreens shows each screen of the main window with the demo
// data of the fake daemon. It checks that each screen shows its data, with
// no error of the screen and no violation of the Content-Security-Policy.
// With SANDPIT_DESKTOP_E2E_SHOTS, it writes the screenshots of
// docs/desktop.md.
func TestDesktopScreens(t *testing.T) {
	f := newFake(t)
	addDemoMCP(f)
	addDemoCheckpoints(f)
	addDemoTasks(f)
	addDemoHistory(f)
	addDemoUsage(f)
	a := StartApp(t, AppOptions{Host: f.Host()})
	// The folders of the New sandbox dialog are in the home folder of the
	// app, so that the screenshots show no path of the test computer.
	for _, p := range []string{"src/my-app/.git", "docs"} {
		if err := os.MkdirAll(filepath.Join(a.Dir, "home", p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	a.Eval(t, "main", `window.__violations = [];
document.addEventListener("securitypolicyviolation", (e) => window.__violations.push(e.effectiveDirective + " " + e.blockedURI));
return true;`)

	steps := []screenStep{
		{route: "/sandboxes", screen: "screen-sandboxes", ready: `$$("tbody tr").length >= 4`, shot: "sandboxes"},
		{
			route: "/sandboxes", screen: "screen-sandboxes", ready: `$$("tbody tr").length >= 4`,
			do: `click(byText("button", "New sandbox"));
await waitFor(() => $('[data-testid="new-sandbox"]'), 5000, "the dialog");
setValue($("#ns-workspace"), "~/src/my-app");
await sleep(600);
if ($("#ns-workspace-warning")) throw new Error("a note on a good folder: " + norm($("#ns-workspace-warning").textContent));`,
			shot: "new-sandbox",
		},
		{
			// The app looks at the folder, and the options give a command.
			route: "/sandboxes", screen: "screen-sandboxes", ready: `$$("tbody tr").length >= 4`,
			do: `click(byText("button", "New sandbox"));
await waitFor(() => $('[data-testid="new-sandbox"]'), 5000, "the dialog");
setValue($("#ns-workspace"), "~/src/no-such-app");
await waitFor(() => norm(($("#ns-workspace-warning") || {}).textContent).includes("This folder does not exist."), 5000, "the note on the folder");
setValue($("#ns-workspace"), "~/src/my-app");
$('[data-testid="advanced"]').open = true;
setValue($("#ns-cpus"), "1");
setValue($("#ns-memory"), "4g");
setValue($("#ns-env"), "NODE_ENV=development");
click(byText("button", "Add a folder"));
await sleep(100);
setValue($("#ns-mounts"), "~/docs");
await sleep(600);
const got = $("#ns-command").value;
const want = " create claude ~/src/my-app --cpus 1 --memory 4GiB --env NODE_ENV=development --mount ~/docs:ro";
if (!got.startsWith("sandpit --host ") || !got.endsWith(want)) throw new Error("the command is " + got);
$('[data-testid="advanced"] summary').scrollIntoView();
await sleep(100);`,
			shot: "new-sandbox-advanced",
		},
		{
			route: "/sandboxes/" + idClaude + "/overview", screen: "screen-sandbox",
			// The cost is the cost of this sandbox, as on the Usage screen.
			ready: `$$('[data-testid="denied-row"]').length >= 1 && $('[data-testid="overview-port"]') &&
  norm(($('[data-testid="overview-tokens"]') || {}).textContent).includes("$3.83 in total")`,
			wait: func() { useDemo(f) }, shot: "overview",
		},
		{
			route: "/sandboxes/" + idClaude + "/network", screen: "screen-sandbox",
			ready: `$$('[data-testid="network-row"]').length >= 6`, shot: "network",
		},
		{
			route: "/sandboxes/" + idCodex + "/diff", screen: "screen-sandbox",
			ready: `$$('[data-testid="change-row"]:not(.folder)').length === 3`,
			do: `click($('[data-testid="change-row"][data-path="internal/server/handler.go"]'));
await waitFor(() => norm(($('[data-testid="patch"]') || {}).textContent).includes("method not allowed"), 10000, "the lines of the change");`,
			shot: "changes",
		},
		{
			// The dialog tells what a restore changes, before the restore.
			route: "/sandboxes/" + idClaude + "/checkpoints", screen: "screen-sandbox",
			ready: `$$('[data-testid="checkpoint-row"]').length === 3`,
			do: `click(byText("button", "Restore…"));
await waitFor(() => norm(($('[data-testid="restore-effects"]') || {}).textContent).includes("/home/demo/src/my-app"), 5000, "what the restore changes");
click($('[data-testid="checkpoint-restore"] .dialog-foot .btn'));
await waitFor(() => !$('[data-testid="checkpoint-restore"]'), 5000, "the end of the dialog");`,
			shot: "checkpoints",
		},
		{route: "/sandboxes/" + idClaude + "/settings", screen: "screen-sandbox", ready: `$("form, dl, table")`, shot: "sandbox-settings"},
		{route: "/tasks", screen: "screen-tasks", ready: `$$('[data-testid="task-row"]').length === 2`},
		{route: "/tasks/7c1e90d2b4a6", screen: "screen-task", ready: `$$('[data-testid="attempt-row"]').length === 3`, shot: "task"},
		{route: "/history", screen: "screen-history", ready: `$$('[data-testid="history-row"]').length === 4`, shot: "history"},
		{route: "/usage", screen: "screen-usage", ready: `$$('[data-testid="usage-row"]').length === 3 && $('[data-testid="budget-row"]')`, shot: "usage"},
		{route: "/policy", screen: "screen-policy", ready: `$$('[data-testid="global-rule"]').length >= 2`, shot: "policy"},
		{route: "/secrets", screen: "screen-secrets", ready: `$$("tbody tr").length >= 2`, shot: "secrets"},
		{route: "/mcp", screen: "screen-mcp", ready: `$$('[data-testid="mcp-row"]').length === 3`, shot: "mcp-servers"},
		{route: "/templates", screen: "screen-templates", ready: `$$("tbody tr").length >= 4`, shot: "templates"},
		{
			route: "/templates", screen: "screen-templates", ready: `$$("tbody tr").length >= 4`,
			do: `click(byText("button", "Add a template"));
await waitFor(() => $$('[data-testid="official-list"] li').length >= 7, 15000, "the agent templates");`,
			shot: "template-add",
		},
		// No screenshot: the screen shows the socket path and the service
		// manager of the test computer.
		{route: "/settings/daemon", screen: "screen-settings", ready: `$("form, dl, table")`},
		{route: "/settings/approvals", screen: "screen-settings", ready: `$("form, input, select")`, shot: "settings-approvals"},
		{route: "/settings/updates", screen: "screen-settings", ready: `$("form, button, dl")`, shot: "settings-updates"},
	}
	for _, s := range steps {
		a.Go(t, s.route, s.screen)
		ready, _ := json.Marshal("the data of " + s.route)
		a.Eval(t, "main", fmt.Sprintf(`await waitFor(() => %s, 15000, %s);
%s
if ($('[data-testid="screen-error"]')) throw new Error("the screen shows an error: " + norm($('[data-testid="screen-error"]').textContent));
return true;`, s.ready, ready, s.do))
		if s.wait != nil {
			s.wait()
		}
		if s.shot != "" {
			screenshot(t, a, "main", s.shot)
		}
		if s.do != "" {
			// Close a dialog, so that the next screen starts clean.
			a.Eval(t, "main", `const d = $("dialog[open], [role=dialog]");
if (d) {
  const cancel = byText("button", "Cancel", d) || byText("button", "Close", d);
  if (cancel) click(cancel);
  else d.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
}
await sleep(200);
return true;`)
		}
	}
	var violations []string
	a.EvalInto(t, "main", `return window.__violations;`, &violations)
	if len(violations) > 0 {
		t.Errorf("CSP violations: %q", violations)
	}
	if !a.Running() {
		t.Fatalf("the app stopped:\n%s", a.Log())
	}
}
