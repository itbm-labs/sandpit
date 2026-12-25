//go:build desktope2e && linux

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// guideCLI is the CLI of TestDesktopFirstSandbox. "sandpit doctor" gives
// one warning. "sandpit template build" writes the output of BuildKit. The
// first build makes the file started, waits for the file fail, and fails.
// The second build waits for the file go, and succeeds.
const guideCLI = `#!/bin/sh
case "$*" in
*doctor*)
	echo '[{"name":"os","status":"ok","message":"Ubuntu 24.04"},{"name":"gvisor","status":"ok","message":"runsc is ready"},{"name":"kvm","status":"warn","message":"This computer has no /dev/kvm. Sandpit uses gVisor.","hint":"Optional: turn on virtualisation in the firmware."}]'
	;;
*"template build --official=claude-code"*)
	echo "#5 [1/4] FROM ghcr.io/itbm-labs/sandpit/base:1"
	echo "#6 [2/4] RUN sandpit-install claude-code"
	if [ -e "$GUIDE_DIR/started" ]; then
		while [ ! -e "$GUIDE_DIR/go" ]; do sleep 0.1; done
		exit 0
	fi
	touch "$GUIDE_DIR/started"
	while [ ! -e "$GUIDE_DIR/fail" ]; do sleep 0.1; done
	echo "Error: the build stopped at step 2 of 4" >&2
	echo "Hint: Check the network connection." >&2
	exit 1
	;;
*)
	echo "Error: the test has no command $*" >&2
	exit 1
	;;
esac
`

// TestDesktopFirstSandbox makes the first sandbox of a new user with the
// guide of the Sandboxes screen. The daemon has no template, and it does
// not build the official agent template. The app downloads the base image,
// builds the template with the CLI, makes the sandbox and opens its
// terminal. The first build fails, and the page of the job shows the error
// of the CLI. With SANDPIT_DESKTOP_E2E_SHOTS, the test writes screenshots of
// docs/desktop.md.
func TestDesktopFirstSandbox(t *testing.T) {
	f := clienttest.New(t)
	f.StrictCreate = true
	f.OpPolls = 8
	dir := t.TempDir()
	const folder = "/home/demo/src/my-app"
	ref, err := officialtemplates.RefFor("claude-code", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	a := StartApp(t, AppOptions{Host: f.Host(), CLI: guideCLI, Env: []string{"GUIDE_DIR=" + dir}})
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

	poll(t, time.Minute, "the build starts", func() error {
		_, err := os.Stat(filepath.Join(dir, "started"))
		return err
	})
	touch := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	touch("fail")
	var text string
	a.EvalInto(t, "main", `const note = await waitFor(() => $('[data-testid="job-panel"] [data-testid="error-note"]'), 15000, "the error of the build");
return norm(note.innerText);`, &text)
	if !strings.Contains(text, "cannot build the claude-code template: the build stopped at step 2 of 4") || !strings.Contains(text, "Check the network connection.") {
		t.Errorf("the page of the job shows the error %q", text)
	}

	// The base image is on the host now, so the second job only builds.
	a.EvalWait(t, "main", `click($('[data-testid="job-retry"]'));
await waitFor(() => { const p = $('[data-testid="job-panel"]'); return p && p.dataset.state === "running" && p.dataset.phase === "build"; }, 15000, "the second build");
await waitFor(() => norm(($('[data-testid="job-progress"]') || {}).textContent) === "Step 2 of 4", 15000, "the step of the build");
return true;`, time.Minute)
	f.Lock()
	f.Templates = append(f.Templates, api.Template{Id: "0123456789ab", Ref: ref})
	f.Unlock()
	touch("go")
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
	if len(f.Pulls) != 1 {
		t.Errorf("the app pulled %q, want one pull of the base image", f.Pulls)
	}
}
