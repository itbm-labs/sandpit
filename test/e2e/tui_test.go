//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Bracketed paste markers. The dashboard turns bracketed paste on, so a
// terminal sends a paste between these markers.
const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

// TestTUI runs the dashboard in a terminal. It attaches to the agent of a
// running sandbox, goes back to the dashboard, sets and removes a secret,
// opens the Templates tab and the System tab, and quits.
func TestTUI(t *testing.T) {
	// The terminal output has no colours, so the checks see plain text.
	t.Setenv("NO_COLOR", "1")
	// The renderer selects the sequences that update a line from TERM.
	// With no TERM (scripts/e2e-rootless.sh and CI clear it), it inserts
	// text in insert mode, so a checked text can have an escape sequence
	// in it. A fixed TERM gives the same output on each host.
	t.Setenv("TERM", "xterm-256color")
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	n := sb.Name

	tm := d.StartTerm(t, "tui")
	// The Sandboxes tab shows the sandbox and its state.
	tm.Expect(n, termTimeout)
	tm.Expect("running", termTimeout)

	// Show only this sandbox, then attach to its agent session.
	tm.Send("/" + n + "\r")
	tm.Expect("1 shown", termTimeout)
	tm.Send("a")
	tm.Expect("Attached to "+n+". Press Ctrl-P Ctrl-Q to go back to the dashboard.", termTimeout)
	tm.Send("echo hi-$((6 * 7))\r")
	tm.Expect("hi-42", termTimeout)
	tm.Send(detachKeys)
	tm.Expect("Back from the agent session of "+n+".", termTimeout)
	if got := d.Inspect(t, n).AgentSession; got == nil || !got.Running {
		t.Fatalf("the agent session does not run after the return to the dashboard: %+v", got)
	}

	// Set a secret for this sandbox. The value goes in as a paste.
	value := fakeSecret("ghp_e2etui")
	tm.Send("4")
	tm.Expect("No command shows a value.", termTimeout)
	tm.Send("n")
	tm.Expect("Set a secret", termTimeout)
	// Name, then the scope: Ctrl-U clears the default scope "global".
	tm.Send("github\r\x15" + n + "\r")
	tm.Expect("The value does not show on the screen.", termTimeout)
	tm.Send(pasteStart + value + pasteEnd)
	tm.Send("\r")
	// The renderer can skip the start of a line that does not change, so
	// look for the text after "Set".
	tm.Expect("the secret github ("+n+")", termTimeout)
	tm.Expect("A running agent reads its placeholders at start.", termTimeout)
	ls := d.MustRun(t, "--format", "json", "secret", "ls").Stdout
	if !strings.Contains(ls, `"github"`) || !strings.Contains(ls, n) {
		t.Fatalf("secret ls does not show the secret github of %s:\n%s", n, ls)
	}
	if strings.Contains(ls, value) {
		t.Fatalf("secret ls shows the value")
	}

	// Remove the secret, with the confirmation.
	tm.Send("/" + n + "\r")
	tm.Expect("1 shown", termTimeout)
	tm.Send("x")
	tm.Expect("Remove the secret github ("+n+")?", termTimeout)
	tm.Send("y")
	tm.Expect("Removed the secret github ("+n+").", termTimeout)
	Poll(t, termTimeout, "secret ls without the secret of the sandbox", func() error {
		if ls := d.MustRun(t, "--format", "json", "secret", "ls").Stdout; strings.Contains(ls, n) {
			return fmt.Errorf("secret ls still shows a secret of %s", n)
		}
		return nil
	})

	// The Templates tab lists the templates. The System tab shows the
	// daemon.
	tm.Send("5")
	tm.Expect("IN USE", termTimeout)
	tm.Send("6")
	tm.Expect("Health", termTimeout)
	tm.Expect("Press r to read again.", termTimeout)

	// q quits with the exit code 0.
	tm.Send("q")
	if code := tm.Wait(time.Minute); code != 0 {
		t.Fatalf("tui exit code %d after q; output:\n%q", code, tm.Output())
	}
	if strings.Contains(tm.Output(), value) {
		t.Fatalf("the terminal output shows the value of the secret")
	}
	// The sandbox still runs after the dashboard quits.
	if got := d.Inspect(t, n).AgentSession; got == nil || !got.Running {
		t.Fatalf("the agent session does not run after the dashboard quits: %+v", got)
	}
}
