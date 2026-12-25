package cli

import (
	"os"
	"strings"
	"testing"
)

// interruptPull runs a pull that does not end, and sends Ctrl-C while the
// CLI waits for it. It returns the exit code.
func (h *harness) interruptPull() int {
	h.t.Helper()
	h.srv.OpPolls = 1 << 30 // the registry stalls
	done := make(chan int, 1)
	go func() { done <- h.run("template", "pull", "registry.example.com/team/codex:1") }()
	waitUntil(h.t, "the CLI waits for the pull", func() bool { return h.operationPolls() > 0 && h.signal(os.Interrupt) })
	return <-done
}

// TestPullInterrupted checks that Ctrl-C cancels a pull on the daemon.
func TestPullInterrupted(t *testing.T) {
	h := newHarness(t)
	if code := h.interruptPull(); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(h.errs(), "Error: the pull was cancelled\n") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, tpl := range h.srv.Templates {
		if strings.Contains(tpl.Ref, "registry.example.com") {
			t.Errorf("the template %s is there after the cancel", tpl.Ref)
		}
	}
}

// TestPullInterruptedOldDaemon checks the message for a daemon that cannot
// cancel a pull: the download goes on.
func TestPullInterruptedOldDaemon(t *testing.T) {
	h := newHarness(t)
	h.srv.NoPullCancel = true
	if code := h.interruptPull(); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(h.errs(), "Error: the daemon did not cancel the pull, so the download goes on: ") ||
		!strings.Contains(h.errs(), "sandpit template ls") {
		t.Errorf("stderr = %q", h.errs())
	}
}
