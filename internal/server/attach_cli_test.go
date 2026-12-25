package server

import (
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/cli"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// When the attach stream ends with no exit frame, the output can be
// incomplete. The CLI must not exit with the code of the command and no
// word, which looks like a full success.
func TestCLIExecLostStreamIsNotSilent(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning, Mode: sandbox.ModeMountless, Backend: "gvisor"})
	mgr.attach = func(id string) (net.Conn, error) {
		// The command exited, but the guest dropped this client before
		// the rest of the output and the exit frame.
		zero := 0
		mgr.mu.Lock()
		if x := mgr.execs[id]; x != nil {
			x.Running, x.ExitCode = false, &zero
		}
		mgr.mu.Unlock()
		a, b := net.Pipe()
		go func() {
			_ = guestproto.WriteTyped(b, guestproto.FrameStdout, []byte("first part\n"))
			b.Close()
		}()
		return a, nil
	}
	code, stdout, stderr := runCLI(serveLocal(t, h), "exec", "box", "--", "cat", "build.log")
	if !strings.Contains(stdout, "first part") {
		t.Errorf("stdout %q", stdout)
	}
	if code != 125 || !strings.Contains(stderr, "before all the output came") || !strings.Contains(stderr, "exited with code 0") {
		t.Fatalf("exit code %d, stderr %q; want 125 and a message", code, stderr)
	}
}

// runCLI runs the CLI with the client c.
func runCLI(c *client.Client, args ...string) (code int, stdout, stderr string) {
	var o, e strings.Builder
	code = cli.Run(cli.Deps{
		Stdin:      strings.NewReader(""),
		Stdout:     &o,
		Stderr:     &e,
		Getenv:     func(string) string { return "" },
		Getwd:      os.Getwd,
		NewClient:  func(string) (*client.Client, error) { return c, nil },
		Notify:     func(chan<- os.Signal, ...os.Signal) {},
		StopNotify: func(chan<- os.Signal) {},
	}, args)
	return code, o.String(), e.String()
}

// When the connection of a session closes before the command exits, the CLI
// tells what happened and what to do next.
func TestCLILostSession(t *testing.T) {
	const id = "0123456789ab"
	for _, tc := range []struct {
		name string
		args []string
		// after changes the state a moment after the connection closed.
		after     func(m *fakeManager)
		want, not []string
	}{
		{
			name: "memory limit",
			after: func(m *fakeManager) {
				sb := m.sandboxes[id]
				sb.State, sb.StopReason, sb.Error = sandbox.StateStopped, sandbox.StopReasonMemoryLimit, "the sandbox needed more than its memory limit of 256 MiB"
			},
			want: []string{"sandbox box stopped before the command exited: the sandbox needed more than its memory limit of 256 MiB"},
			not:  []string{"Hint"},
		},
		{
			name: "stopped by a user",
			after: func(m *fakeManager) {
				m.sandboxes[id].State = sandbox.StateStopped
			},
			want: []string{"sandbox box stopped before the command exited", "sandpit start box"},
		},
		{
			name:  "removed",
			after: func(m *fakeManager) { delete(m.sandboxes, id) },
			want:  []string{"sandbox box was removed before the command exited"},
		},
		{
			name: "still runs",
			after: func(m *fakeManager) {
				for _, x := range m.execs {
					x.Running = true
				}
			},
			want: []string{"the command still runs in sandbox box", "sandpit exec box -- ps"},
		},
		{
			name: "the agent still runs",
			args: []string{"attach", "box"},
			after: func(m *fakeManager) {
				for _, x := range m.execs {
					x.Running = true
				}
			},
			want: []string{"the agent still runs in sandbox box", "sandpit attach box"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			mgr := h.withFakeManager()
			mgr.add(&sandbox.Sandbox{ID: id, Name: "box", State: sandbox.StateRunning, Mode: sandbox.ModeMountless, Backend: "gvisor"})
			mgr.attach = func(string) (net.Conn, error) {
				mgr.mu.Lock()
				for _, x := range mgr.execs {
					x.Running, x.ExitCode = false, nil
				}
				mgr.mu.Unlock()
				a, b := net.Pipe()
				b.Close()
				time.AfterFunc(150*time.Millisecond, func() {
					mgr.mu.Lock()
					defer mgr.mu.Unlock()
					tc.after(mgr)
				})
				return a, nil
			}
			args := tc.args
			if args == nil {
				args = []string{"exec", "box", "--", "make"}
			}
			code, _, stderr := runCLI(serveLocal(t, h), args...)
			if code != 125 {
				t.Errorf("exit code %d, want 125", code)
			}
			for _, w := range tc.want {
				if !strings.Contains(stderr, w) {
					t.Errorf("stderr %q does not have %q", stderr, w)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(stderr, w) {
					t.Errorf("stderr %q has %q", stderr, w)
				}
			}
		})
	}
}

// A command that ends with a signal because the daemon stops the sandbox at
// its disk limit has an exit code, but the user must know the cause.
func TestCLIExecTellsWhyTheSandboxStops(t *testing.T) {
	const id = "0123456789ab"
	const why = "the daemon stopped the sandbox because its disk uses 300 MiB, more than its limit of 100 MiB"
	for _, tc := range []struct {
		name, reason, msg string
		state             sandbox.State
		code              int
		want              bool
	}{
		{"disk limit", sandbox.StopReasonDiskLimit, why, sandbox.StateStopping, 143, true},
		{"already stopped", sandbox.StopReasonDiskLimit, why, sandbox.StateStopped, 137, true},
		{"stopped by a user", "", "", sandbox.StateStopping, 143, false},
		{"a signal in a running sandbox", "", "", sandbox.StateRunning, 143, false},
		{"no signal", sandbox.StopReasonDiskLimit, why, sandbox.StateStopping, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			mgr := h.withFakeManager()
			mgr.add(&sandbox.Sandbox{ID: id, Name: "box", State: sandbox.StateRunning, Mode: sandbox.ModeMountless, Backend: "gvisor"})
			mgr.attach = func(string) (net.Conn, error) {
				mgr.mu.Lock()
				sb := mgr.sandboxes[id]
				sb.State, sb.StopReason, sb.Error = tc.state, tc.reason, tc.msg
				mgr.mu.Unlock()
				a, b := net.Pipe()
				go func() {
					_ = guestproto.WriteTyped(b, guestproto.FrameExit, fmt.Appendf(nil, `{"exit_code":%d}`, tc.code))
					b.Close()
				}()
				return a, nil
			}
			code, _, stderr := runCLI(serveLocal(t, h), "exec", "box", "--", "make")
			if code != tc.code {
				t.Errorf("exit code %d, want %d", code, tc.code)
			}
			if got := strings.Contains(stderr, "the command ended because sandbox box stopped: "+why); got != tc.want {
				t.Errorf("stderr %q, want the cause: %v", stderr, tc.want)
			}
		})
	}
}

// The kernel of the host can kill a command while the sandbox continues to
// run. The exit code 137 does not tell the user why.
func TestCLIExecTellsMemoryKill(t *testing.T) {
	const id = "0123456789ab"
	const what = "the kernel of the host stopped a process in sandbox box while the command ran, because "
	const limit, host = sandbox.StopReasonMemoryLimit, sandbox.StopReasonHostMemory
	for _, tc := range []struct {
		name, reason string
		// before is the time from the kill to the attach.
		before time.Duration
		code   int
		want   string
	}{
		{"memory limit", limit, 0, 137, what + "the sandbox needed more than its memory limit of 128 MiB. To give it more memory, run: sandpit update box --memory SIZE."},
		{"memory of the host", host, 0, 137, what + "the host had no free memory."},
		{"before the command", limit, time.Minute, 137, ""},
		{"another signal", limit, 0, 143, ""},
		{"no killed process", "", 0, 137, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			mgr := h.withFakeManager()
			mgr.add(&sandbox.Sandbox{ID: id, Name: "box", State: sandbox.StateRunning, Mode: sandbox.ModeMountless, Backend: "gvisor",
				Resources: backend.Resources{MemoryBytes: 128 << 20}})
			mgr.attach = func(string) (net.Conn, error) {
				if tc.reason != "" {
					mgr.mu.Lock()
					mgr.sandboxes[id].MemoryKill = &sandbox.MemoryKill{Reason: tc.reason, Count: 1, At: time.Now().Add(-tc.before)}
					mgr.mu.Unlock()
				}
				a, b := net.Pipe()
				go func() {
					_ = guestproto.WriteTyped(b, guestproto.FrameExit, fmt.Appendf(nil, `{"exit_code":%d}`, tc.code))
					b.Close()
				}()
				return a, nil
			}
			code, _, stderr := runCLI(serveLocal(t, h), "exec", "box", "--", "make")
			if code != tc.code {
				t.Errorf("exit code %d, want %d", code, tc.code)
			}
			if tc.want == "" && strings.Contains(stderr, "the kernel") || !strings.Contains(stderr, tc.want) {
				t.Errorf("stderr %q, want %q", stderr, tc.want)
			}
		})
	}
}
