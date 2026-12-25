//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// detachKeys are Ctrl-P Ctrl-Q.
const detachKeys = "\x10\x11"

// termTimeout is the time for an answer in an attached terminal.
const termTimeout = 30 * time.Second

func TestAttach(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t), "-e", "E2E_AGENT_ENV=from-create")
	n := sb.Name

	// Attach, type a command, see its output, detach.
	tm := d.StartTerm(t, "attach", n)
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", termTimeout)
	tm.Send("export E2E_MARK=kept; echo agent-$((6 * 7))-$E2E_AGENT_ENV\r")
	tm.Expect("agent-42-from-create", termTimeout)
	tm.Send(detachKeys)
	tm.Expect("Detached from "+n+".", termTimeout)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Fatalf("attach exit code %d after a detach; output:\n%q", code, tm.Output())
	}

	// The agent session keeps running.
	got := d.Inspect(t, n)
	if got.AgentSession == nil || !got.AgentSession.Running {
		t.Fatalf("the agent session does not run after a detach: %+v", got.AgentSession)
	}
	if r := d.MustRun(t, "inspect", n); !strings.Contains(r.Stdout, "running") {
		t.Errorf("inspect: %s", r)
	}

	// Attach again: the same shell, with its variable.
	tm = d.StartTerm(t, "attach", n)
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", termTimeout)
	tm.Send("echo mark-$E2E_MARK\r")
	tm.Expect("mark-kept", termTimeout)
	// The end of the agent ends the attach with its exit code.
	tm.Send("exit 3\r")
	if code := tm.Wait(time.Minute); code != 3 {
		t.Fatalf("attach exit code %d after the agent exited with 3; output:\n%q", code, tm.Output())
	}
	Poll(t, time.Minute, "the agent session has exited", func() error {
		s := d.Inspect(t, n).AgentSession
		if s == nil || s.Running || s.ExitCode == nil || *s.ExitCode != 3 {
			return fmt.Errorf("agent session %+v", s)
		}
		return nil
	})

	// The next attach starts a new agent session.
	tm = d.StartTerm(t, "attach", n)
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", termTimeout)
	tm.Send("echo new-${E2E_MARK:-session}\r")
	tm.Expect("new-session", termTimeout)
	tm.Send(detachKeys)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Fatalf("attach exit code %d; output:\n%q", code, tm.Output())
	}
}

// TestAttachStartsStoppedSandbox checks that attach starts a stopped
// sandbox.
func TestAttachStartsStoppedSandbox(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t), "--no-start")
	tm := d.StartTerm(t, "attach", sb.Name)
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", time.Minute)
	tm.Send("echo up-$((1 + 1))\r")
	tm.Expect("up-2", termTimeout)
	tm.Send(detachKeys)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Fatalf("attach exit code %d; output:\n%q", code, tm.Output())
	}
	if s := d.Inspect(t, sb.Name); s.State != api.SandboxStateRunning {
		t.Errorf("state after attach: %s", s.State)
	}
}

// TestRun checks sandpit run: -d makes and starts a sandbox, and a later
// run for the same folder and agent attaches to it.
func TestRun(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	name := UniqueName("run")
	r := d.Run(t, "run", "-d", "shell", ws, "--template", Template(), "--name", name)
	d.CleanupSandbox(t, name)
	if r.Code != 0 || !strings.Contains(r.Stdout, "Sandbox "+name+" runs (running).") {
		t.Fatalf("run -d: %s", r)
	}
	// With no AGENT, run uses the one sandbox of the folder.
	tm := d.StartTerm(t, "run", ws)
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", time.Minute)
	tm.Send("echo in-$SANDPIT_SANDBOX\r")
	tm.Expect("in-"+name, termTimeout)
	tm.Send(detachKeys)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Fatalf("run exit code %d; output:\n%q", code, tm.Output())
	}
	if n := countNamed(listJSON(t, d, "-a"), ws); n != 1 {
		t.Errorf("%d sandboxes for the folder after two runs, want 1", n)
	}
	// run for a folder with no sandbox and no agent is an error.
	if r := d.Run(t, "run", NewWorkspace(t)); r.Code != 125 || !strings.Contains(r.Stderr, "no sandbox exists") {
		t.Errorf("run with no sandbox and no agent: %s", r)
	}
}
