//go:build desktope2e && linux

package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// guideCLI is the CLI of TestDesktopFirstSandbox. "sandpit doctor" gives
// one warning.
const guideCLI = `#!/bin/sh
case "$*" in
*doctor*)
	echo '[{"name":"os","status":"ok","message":"Ubuntu 24.04"},{"name":"gvisor","status":"ok","message":"runsc is ready"},{"name":"kvm","status":"warn","message":"This computer has no /dev/kvm. Sandpit uses gVisor.","hint":"Optional: turn on virtualisation in the firmware."}]'
	;;
*)
	echo "Error: the test has no command $*" >&2
	exit 1
	;;
esac
`

// TestDesktopFirstSandbox makes the first sandbox of a new user with the
// guide of the Sandboxes screen. The daemon has no template: it downloads the
// base image, makes the official agent template and makes the sandbox. The app
// shows these parts, and opens the terminal of the sandbox. The first try
// fails, and the page of the job shows the error of the daemon. With
// SANDPIT_DESKTOP_E2E_SHOTS, the test writes screenshots of docs/desktop.md.
func TestDesktopFirstSandbox(t *testing.T) {
	f := clienttest.New(t)
	f.StrictCreate = true
	f.OpPolls = 8
	hint := "Check the network connection."
	f.FailCreate = &api.Error{Code: "unavailable", Message: "cannot download Claude Code: the connection broke", Hint: &hint}
	const folder = "/home/demo/src/my-app"
	ref, err := officialtemplates.RefFor("claude-code", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	a := StartApp(t, AppOptions{Host: f.Host(), CLI: guideCLI})
	a.Go(t, "/sandboxes", "screen-sandboxes")

	a.EvalWait(t, "main", `const setup = await waitFor(() => $('[data-testid="setup"]'), 15000, "the guide");
await waitFor(() => norm($('[data-testid="setup-check"]').textContent) === "This computer is ready, with 1 warning.", 15000, "the checks of the computer");
await waitFor(() => norm($('[data-testid="agent-claude"]').textContent).includes("First download"), 15000, "the state of the agent");
setValue($("#setup-workspace"), "`+folder+`");
return true;`, time.Minute)
	screenshot(t, a, "main", "setup")

	a.EvalWait(t, "main", `click($('[data-testid="setup-create"]'));
const panel = await waitFor(() => $('[data-testid="job-panel"]'), 15000, "the page of the job");
await waitFor(() => /^[0-9.]+ [KMG]iB of /.test(norm(($('[data-testid="job-progress"]') || {}).textContent)), 15000, "the bytes of the download");
return true;`, time.Minute)
	screenshot(t, a, "main", "job")

	var text string
	a.EvalInto(t, "main", `const note = await waitFor(() => $('[data-testid="job-panel"] [data-testid="error-note"]'), 30000, "the error of the daemon");
return norm(note.innerText);`, &text)
	if !strings.Contains(text, f.FailCreate.Message) || !strings.Contains(text, hint) {
		t.Errorf("the page of the job shows the error %q", text)
	}

	// The base image is on the host now, so the second job has no download.
	f.Lock()
	f.FailCreate = nil
	f.Templates = append(f.Templates, api.Template{Id: "0123456789ab", Ref: officialtemplates.DefaultBaseImage()})
	f.OpPolls = 1 << 20
	f.Unlock()
	a.EvalWait(t, "main", `click($('[data-testid="job-retry"]'));
await waitFor(() => { const p = $('[data-testid="job-panel"]'); return p && p.dataset.state === "running" && p.dataset.phase === "build"; }, 15000, "the build of the second job");
return true;`, time.Minute)
	f.Lock()
	f.OpPolls = 1
	f.Unlock()
	a.EvalWait(t, "main", `await waitFor(() => /^#\/sandboxes\/[^/]+\/terminal$/.test(location.hash) && $('[data-testid="terminal-tab"]'), 30000, "the terminal of the new sandbox");
return true;`, time.Minute)

	// No question comes to a new user, because approvals are off. The
	// Approvals screen says so, and turns them on.
	a.Go(t, "/approvals", "screen-approvals")
	a.Eval(t, "main", `await waitFor(() => $('[data-testid="approvals-off"]'), 15000, "the message that approvals are off"); return true;`)
	screenshot(t, a, "main", "approvals-off")
	a.Eval(t, "main", `click(byText("button", "Turn on approvals"));
await waitFor(() => $('[data-testid="approvals-empty"]') && !$('[data-testid="approvals-off"]'), 15000, "the screen with approvals on");
return true;`)

	f.Lock()
	defer f.Unlock()
	if !f.Policy.Approvals.Enabled {
		t.Error("the button did not turn the approvals on")
	}
	if len(f.Sandboxes) != 1 {
		t.Fatalf("the daemon has %d sandboxes, want 1", len(f.Sandboxes))
	}
	for _, sb := range f.Sandboxes {
		if sb.Template.Ref != ref || sb.Workspace == nil || *sb.Workspace != folder {
			t.Errorf("the new sandbox: %+v", sb)
		}
	}
	if len(f.Pulls) != 0 {
		t.Errorf("the app pulled %q, but the daemon makes the template in the create", f.Pulls)
	}
}
