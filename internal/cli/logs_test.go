package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestLogs(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped})
	h.srv.AddSandbox(api.Sandbox{Name: "new", Agent: "claude", State: api.SandboxStateStopped})
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	h.srv.Logs = map[string][]api.SandboxLogEntry{"box": {
		{Source: api.LogSourceHelper, Time: &at, Message: "level=INFO msg=started"},
		{Source: api.LogSourceAgent, Time: &at, Message: "one"},
		{Source: api.LogSourceAgent, Message: "two \x1b[2J\u202e"},
	}}

	h.mustRun(0, "logs", "box")
	if want := "[helper] level=INFO msg=started\none\ntwo \\x1b[2J\\u202e\n"; h.out() != want {
		t.Errorf("logs = %q, want %q", h.out(), want)
	}
	// One source needs no prefix.
	h.mustRun(0, "logs", "box", "--source", "helper", "--timestamps")
	if want := at.Local().Format(logTimeLayout) + " level=INFO msg=started\n"; h.out() != want {
		t.Errorf("logs --source helper = %q, want %q", h.out(), want)
	}
	h.mustRun(0, "logs", "box", "-n", "1", "--source=agent")
	if want := "two \\x1b[2J\\u202e\n"; h.out() != want {
		t.Errorf("logs -n 1 = %q, want %q", h.out(), want)
	}
	h.mustRun(0, "logs", "box", "--json")
	var e api.SandboxLogEntry
	first, _, _ := strings.Cut(h.out(), "\n")
	if err := json.Unmarshal([]byte(first), &e); err != nil || e.Source != api.LogSourceHelper || !e.Time.Equal(at) || strings.Count(h.out(), "\n") != 3 || strings.Contains(h.out(), "\x1b") {
		t.Errorf("logs --json = %q, error %v", h.out(), err)
	}

	h.mustRun(0, "logs", "new")
	if h.out() != "" || !strings.Contains(h.errs(), "No log lines of sandbox new.") {
		t.Errorf("no lines: %q, %q", h.out(), h.errs())
	}
	h.mustRun(exitSandpit, "logs", "none")
	h.mustRun(exitSandpit, "logs")
	h.mustRun(exitSandpit, "logs", "box", "new")
	h.mustRun(exitSandpit, "logs", "box", "--source", "other")
	if !strings.Contains(h.errs(), "use agent or helper") {
		t.Errorf("unknown source: %q", h.errs())
	}
	h.mustRun(exitSandpit, "logs", "box", "--tail", "-1")

	h.srv.NoUpdate = true
	h.mustRun(exitSandpit, "logs", "box")
	if !strings.Contains(h.errs(), "the daemon is older than this CLI and cannot show the logs of a sandbox") {
		t.Errorf("old daemon: %q", h.errs())
	}
}

func TestLogsFollow(t *testing.T) {
	h := newHarness(t)
	sb := h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.Logs = map[string][]api.SandboxLogEntry{"box": {{Source: api.LogSourceAgent, Message: "one"}}}
	follow := make(chan api.SandboxLogEntry)
	h.srv.LogFollow = follow
	start := func() chan int {
		done := make(chan int, 1)
		go func() { done <- h.run("logs", "box", "-f") }()
		waitUntil(t, "the first line", func() bool { return h.out() == "one\n" })
		return done
	}

	// Ctrl+C ends the command with no error.
	done := start()
	follow <- api.SandboxLogEntry{Source: api.LogSourceAgent, Message: "two"}
	waitUntil(t, "the new line", func() bool { return h.out() == "one\ntwo\n" })
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 || h.errs() != "" {
		t.Errorf("Ctrl+C: exit %d, %q", code, h.errs())
	}

	// The stream ends although the sandbox runs.
	done = start()
	close(follow)
	if code := <-done; code != exitSandpit || !strings.Contains(h.errs(), "ended, but the sandbox runs") {
		t.Errorf("end of the stream: exit %d, %q", code, h.errs())
	}
	h.srv.Lock()
	sb.State = api.SandboxStateStopped
	h.srv.Unlock()
	h.mustRun(0, "logs", "box", "-f")
	if !strings.Contains(h.errs(), "Sandbox box is stopped. To start it, run: sandpit start box") {
		t.Errorf("stopped sandbox: %q", h.errs())
	}
}
