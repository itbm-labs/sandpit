//go:build desktope2e && linux

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// createErrorJS makes a sandbox with the agent shell in the folder
// cfg.workspace with the New sandbox dialog, and returns the error that
// the dialog shows.
const createErrorJS = `await waitFor(() => { const b = byText("button", "New sandbox"); return b && !b.disabled; }, 15000, "the New sandbox button");
click(byText("button", "New sandbox"));
const dialog = await waitFor(() => $('[data-testid="new-sandbox"]'), 5000, "the dialog");
click(await waitFor(() => $('[data-testid="new-sandbox"] [data-testid="agent-shell"] input'), 5000, "the agent shell"));
setValue($("#ns-workspace"), cfg.workspace);
await sleep(100);
click(byText("button", "Create", dialog));
const note = await waitFor(() => $('[data-testid="error-note"]', dialog), 30000, "the error of the create");
return { code: note.dataset.code, text: norm(note.innerText) };`

// shownError is an error on a page of the app.
type shownError struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// TestDesktopDaemonError causes an error of a real sandpitd in the app, and
// checks that the page shows the message and the hint of the daemon. Wails
// marshals the errors of the bound methods, so no test of the front end or
// of a Go package covers this path. The daemon refuses the create before
// it needs a backend, so the test needs no gVisor.
func TestDesktopDaemonError(t *testing.T) {
	if os.Geteuid() == 0 && os.Getenv(rootEnv) != "1" {
		t.Skipf("the app never runs as root: run this test as a user that is not root, or set %s=1", rootEnv)
	}
	d := startSandpitd(t, map[string]any{"backend": "gvisor"})
	a := StartApp(t, AppOptions{Host: "unix://" + d.paths.Socket()})
	a.Go(t, "/sandboxes", "screen-sandboxes")

	missing := filepath.Join(t.TempDir(), "no-such-folder")
	cfg, _ := json.Marshal(map[string]string{"workspace": missing})
	var got shownError
	b := a.EvalWait(t, "main", "const cfg = "+string(cfg)+";\n"+createErrorJS, time.Minute)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := shownError{
		Code: "invalid_argument",
		Text: "Cannot create the sandbox: workspace " + missing + " does not exist\nGive a folder that exists.",
	}
	if got != want {
		t.Errorf("the page shows the error %+v, want %+v", got, want)
	}

	// The front end handles some codes itself: a sandbox that does not
	// exist gives a note, not an error.
	a.Go(t, "/sandboxes/no-such-sandbox/terminal", "screen-sandbox")
	a.Eval(t, "main", `await waitFor(() => $('[data-testid="sandbox-gone"]'), 15000, "the note about the sandbox that is gone"); return true;`)
}
