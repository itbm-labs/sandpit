package tui

import (
	"strings"
	"testing"
)

// TestResourceAlert checks that the dashboard shows an alert about the disk
// or the memory in the info line, with no control character, and that a key
// removes it.
func TestResourceAlert(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	h.srv.Publish("alert", "claude-app", map[string]any{"kind": "git-config", "message": "Another alert."})
	h.srv.Publish("alert", "", map[string]any{"kind": "host-disk", "message": "The disk of the host has only 5 GiB free.\x1b[2J When it is full"})
	h.waitText("The disk of the host has only 5 GiB free.")
	if f := h.frame(); strings.Contains(f, "\x1b") || strings.Contains(f, "Another alert") {
		t.Errorf("the screen:\n%q", f)
	}
	h.press("down")
	h.waitText("3 sandboxes, 1 running")
}
