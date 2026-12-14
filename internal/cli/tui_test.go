package cli

import (
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/itbm/sandpit/pkg/api"
)

// TestTUIRefusals checks that sandpit tui does not start with no terminal,
// with --no-input or with a short --refresh, and that it does not connect
// to the daemon then.
func TestTUIRefusals(t *testing.T) {
	tests := []struct {
		name   string
		isTerm bool
		args   []string
		want   string
	}{
		{"no terminal", false, []string{"tui"}, "sandpit tui needs a terminal"},
		{"no input", true, []string{"--no-input", "tui"}, "sandpit tui is interactive, so it does not run with --no-input"},
		{"short refresh", true, []string{"tui", "--refresh", "100ms"}, "--refresh must be 500ms or more"},
		{"argument", true, []string{"tui", "box"}, "sandpit tui takes no arguments"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.term.isTerm = tt.isTerm
			h.mustRun(exitSandpit, tt.args...)
			if !strings.Contains(h.errs(), tt.want) {
				t.Errorf("stderr = %q, want %q", h.errs(), tt.want)
			}
			if h.out() != "" {
				t.Errorf("stdout = %q, want nothing", h.out())
			}
			h.srv.Lock()
			n := len(h.srv.Requests)
			h.srv.Unlock()
			if n != 0 {
				t.Errorf("sandpit tui sent %d requests", n)
			}
		})
	}
}

// TestTUIUnknownSandbox checks that --sandbox with a sandbox that does not
// exist fails before the dashboard takes the screen.
func TestTUIUnknownSandbox(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	h.mustRun(exitSandpit, "tui", "--sandbox", "nosuch")
	if !strings.Contains(h.errs(), `"nosuch"`) || h.out() != "" {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
}

// TestTUIDaemonDown checks that sandpit tui fails before it takes the
// screen when the daemon does not answer.
func TestTUIDaemonDown(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	h.srv.Close()
	h.mustRun(exitSandpit, "tui")
	if h.out() != "" || !strings.Contains(h.errs(), "daemon") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
}

// TestTUIQuit checks that the dashboard shows the sandboxes and that q
// ends it with exit code 0. --sandbox takes an ID as well as a name.
func TestTUIQuit(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "box", Agent: "claude", State: api.SandboxStateRunning})
	h.term.isTerm = true
	h.env["NO_COLOR"] = "1"
	in, inW := io.Pipe()
	defer inW.Close()
	h.stdin = in
	done := make(chan int, 1)
	go func() { done <- h.run("tui", "--sandbox", "0123456789ab", "--refresh", "1s") }()
	// With an error (for example "Cannot show the sandbox"), the info line
	// shows the error and not the number of sandboxes.
	waitUntil(t, "the dashboard shows the sandbox", func() bool {
		return strings.Contains(h.out(), "box") && strings.Contains(h.out(), "1 sandbox, 1 running")
	})
	if _, err := inW.Write([]byte("q")); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d, want 0; stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sandpit tui did not end after q")
	}
	if regexp.MustCompile(`\x1b\[[0-9;:]*m`).MatchString(h.out()) {
		t.Errorf("the output with NO_COLOR has colours: %q", h.out())
	}
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/0123456789ab")); n == 0 {
		t.Error("sandpit tui --sandbox ID did not check the sandbox")
	}
}
