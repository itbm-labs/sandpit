package cli

import (
	"io"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestAttachTTYSignalsEndAttach checks that a signal to the CLI, for example
// SIGHUP when the terminal closes, ends the attach to the agent session and
// is not sent to the agent: the agent keeps running.
func TestAttachTTYSignalsEndAttach(t *testing.T) {
	for _, tc := range []struct {
		sig     syscall.Signal
		message bool
	}{
		{syscall.SIGHUP, false},
		{syscall.SIGTERM, true},
		{syscall.SIGINT, true},
	} {
		t.Run(tc.sig.String(), func(t *testing.T) {
			h := newHarness(t)
			sb := h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
			h.term.isTerm = true
			pr, pw := io.Pipe()
			defer pw.Close()
			h.stdin = pr
			done := make(chan int, 1)
			go func() { done <- h.run("attach", "box") }()
			waitUntil(t, "attach subscribes to "+tc.sig.String(), func() bool {
				x, ok := h.srv.Exec(sb.Id + ".agent")
				return ok && x.Attaches > 0 && h.signal(tc.sig)
			})
			if code := <-done; code != 128+int(tc.sig) {
				t.Fatalf("exit %d, want %d; stderr %q", code, 128+int(tc.sig), h.errs())
			}
			x, _ := h.srv.Exec(sb.Id + ".agent")
			if len(x.Signals) != 0 || !x.Running {
				t.Errorf("agent session: signals %v, running %v", x.Signals, x.Running)
			}
			if got := strings.Contains(h.errs(), "Detached from box. The session keeps running."); got != tc.message {
				t.Errorf("detach message %v, want %v: %q", got, tc.message, h.errs())
			}
			if h.term.raw != 1 || h.term.restored != 1 {
				t.Errorf("raw %d restored %d", h.term.raw, h.term.restored)
			}
		})
	}
}

// TestExecTTYGetsNoSignals checks that exec -t sends no signal frames, and
// that a signal ends the attach with a message about the command session.
func TestExecTTYGetsNoSignals(t *testing.T) {
	h := newHarness(t)
	sb := h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	done := make(chan int, 1)
	go func() { done <- h.run("exec", "-t", "box", "--", "wait-signal") }()
	var id string
	waitUntil(t, "exec -t attaches", func() bool {
		h.srv.Lock()
		for k, x := range h.srv.Execs {
			if x.Attaches > 0 && x.Sandbox == "box" {
				id = k
			}
		}
		h.srv.Unlock()
		return id != "" && h.signal(os.Interrupt)
	})
	if code := <-done; code != 130 {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	x, _ := h.srv.Exec(id)
	if len(x.Signals) != 0 || !x.Running {
		t.Errorf("command session: signals %v, running %v", x.Signals, x.Running)
	}
	if !strings.HasPrefix(id, sb.Id+".") || !strings.Contains(h.errs(), "Detached from the command session "+id+" in box") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestExecDetachHint checks the message after a detach from exec -it: sandpit
// attach goes to the agent session, so the message must not name it.
func TestExecDetachHint(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.term.isTerm = true
	h.stdin = strings.NewReader("ls\x10\x11")
	h.mustRun(0, "exec", "-it", "box", "--", "bash")
	if !strings.Contains(h.errs(), "Detached from the command session ") || !strings.Contains(h.errs(), "It keeps running until it exits or the sandbox stops.") ||
		strings.Contains(h.errs(), "sandpit attach") {
		t.Errorf("stderr = %q", h.errs())
	}
	// The agent session keeps the hint.
	h.stdin = strings.NewReader("ls\x10\x11")
	h.mustRun(0, "attach", "box")
	if !strings.Contains(h.errs(), "Attach again with: sandpit attach box") {
		t.Errorf("attach stderr = %q", h.errs())
	}
}

// TestRunDetachStartsAgent checks that run -d starts the agent of a running
// sandbox when the agent exited, and does not attach.
func TestRunDetachStartsAgent(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws,
		AgentSession: &api.AgentSession{ExecId: "x.agent", Running: false, ExitCode: ptr(0)}})
	h.mustRun(0, "run", "claude", ws, "-d")
	if !strings.Contains(h.out(), "Sandbox claude-app runs in the background. Attach to the agent with: sandpit attach claude-app") {
		t.Errorf("stdout = %q", h.out())
	}
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/exec")
	if len(reqs) != 1 {
		t.Fatalf("%d exec requests, want 1", len(reqs))
	}
	var x api.ExecCreate
	h.body("POST", "/v1/sandboxes/claude-app/exec", &x)
	if x.Agent == nil || !*x.Agent || x.Tty == nil || !*x.Tty {
		t.Errorf("exec body = %+v", x)
	}
	h.srv.Lock()
	for _, r := range h.srv.Requests {
		if strings.HasSuffix(r.Path, "/attach") {
			t.Errorf("run -d attached: %s %s", r.Method, r.Path)
		}
	}
	h.srv.Unlock()

	// The agent runs: run -d starts nothing.
	h.srv.Lock()
	for _, sb := range h.srv.Sandboxes {
		sb.AgentSession = &api.AgentSession{ExecId: "x.agent", Running: true}
	}
	h.srv.Unlock()
	h.mustRun(0, "run", "claude", ws, "-d")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/exec")); n != 1 {
		t.Errorf("%d exec requests, want 1", n)
	}
}
