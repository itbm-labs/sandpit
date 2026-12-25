//go:build desktope2e && linux

package e2e

import (
	"encoding/json"
	"fmt"
	"testing"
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
	// shot is the name of the screenshot. Empty: no screenshot.
	shot string
}

// TestDesktopScreens shows each screen of the main window with the demo
// data of the fake daemon. It checks that each screen shows its data, with
// no error of the screen and no violation of the Content-Security-Policy.
// With SANDPIT_DESKTOP_E2E_SHOTS, it writes the screenshots of
// docs/desktop.md.
func TestDesktopScreens(t *testing.T) {
	f := newFake(t)
	a := StartApp(t, AppOptions{Host: f.Host()})
	a.Eval(t, "main", `window.__violations = [];
document.addEventListener("securitypolicyviolation", (e) => window.__violations.push(e.effectiveDirective + " " + e.blockedURI));
return true;`)

	steps := []screenStep{
		{route: "/sandboxes", screen: "screen-sandboxes", ready: `$$("tbody tr").length >= 4`, shot: "sandboxes"},
		{
			route: "/sandboxes", screen: "screen-sandboxes", ready: `$$("tbody tr").length >= 4`,
			do: `click(byText("button", "New sandbox"));
await waitFor(() => $('[data-testid="new-sandbox"]'), 5000, "the dialog");
setValue($("#ns-workspace"), "/home/demo/src/my-app");
await sleep(200);`,
			shot: "new-sandbox",
		},
		{
			route: "/sandboxes/" + idClaude + "/network", screen: "screen-sandbox",
			ready: `$$('[data-testid="network-row"]').length >= 6`, shot: "network",
		},
		{
			route: "/sandboxes/" + idCodex + "/diff", screen: "screen-sandbox",
			ready: `$$('[data-testid="change-row"]').length === 3`,
			do: `click($('input[aria-label="Select all changes"]'));
await sleep(100);
click($('button[aria-label="Show the patch of the selection"]') || byText("button", "Show the patch of the selection"));
await waitFor(() => norm(($('[data-testid="patch"]') || {}).textContent).includes("diff --git"), 10000, "the patch");`,
			shot: "changes",
		},
		{route: "/sandboxes/" + idClaude + "/settings", screen: "screen-sandbox", ready: `$("form, dl, table")`, shot: "sandbox-settings"},
		{route: "/policy", screen: "screen-policy", ready: `$$('[data-testid="global-rule"]').length >= 2`, shot: "policy"},
		{route: "/secrets", screen: "screen-secrets", ready: `$$("tbody tr").length >= 2`, shot: "secrets"},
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
