package cli

import (
	"os"
	"strings"
	"testing"
)

// TestFirstContact checks that the first command of a new user leads to
// setup, and that a user with files of Sandpit gets the old hint only.
func TestFirstContact(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	h.probes = newFakeHost(t).probes(t)
	const start = "Start the daemon with: sandpit daemon start"
	h.mustRun(125, "run", "shell")
	has(t, h.errs(), "Error: cannot connect to the Sandpit daemon", "Hint: "+setupHint+". "+start)
	h.run("doctor")
	has(t, h.out(), "Hint: "+start+". "+setupHint)

	h.writeSettingsFile("backend: gvisor\n")
	h.mustRun(125, "run", "shell")
	if has(t, h.errs(), "Hint: "+start); strings.Contains(h.errs(), "setup") {
		t.Errorf("a computer with settings: %s", h.errs())
	}
	if err := os.RemoveAll(h.paths.ConfigDir); err != nil {
		t.Fatal(err)
	}
	// Another daemon says nothing about this computer.
	h.env["SANDPIT_HOST"] = "unix://" + h.wd + "/none.sock"
	h.mustRun(125, "run", "shell")
	if has(t, h.errs(), "Hint: "+start); strings.Contains(h.errs(), "setup") {
		t.Errorf("another daemon: %s", h.errs())
	}

	h.mustRun(0, "--help")
	has(t, h.out(), "Examples:\n  sandpit setup\n")
}
