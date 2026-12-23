package server

import (
	"net"
	"os"
	"strings"
	"testing"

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
	c := serveUnix(t, h)
	var stdout, stderr strings.Builder
	code := cli.Run(cli.Deps{
		Stdin:      strings.NewReader(""),
		Stdout:     &stdout,
		Stderr:     &stderr,
		Getenv:     func(string) string { return "" },
		Getwd:      os.Getwd,
		NewClient:  func(string) (*client.Client, error) { return c, nil },
		Notify:     func(chan<- os.Signal, ...os.Signal) {},
		StopNotify: func(chan<- os.Signal) {},
	}, []string{"exec", "box", "--", "cat", "build.log"})
	if !strings.Contains(stdout.String(), "first part") {
		t.Errorf("stdout %q", stdout.String())
	}
	if code != 125 || !strings.Contains(stderr.String(), "before all the output came") || !strings.Contains(stderr.String(), "exited with code 0") {
		t.Fatalf("exit code %d, stderr %q; want 125 and a message", code, stderr.String())
	}
}
