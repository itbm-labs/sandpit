package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// operationPolls returns the number of polls of operations.
func (h *harness) operationPolls() int {
	h.srv.Lock()
	defer h.srv.Unlock()
	n := 0
	for _, r := range h.srv.Requests {
		if r.Method == "GET" && strings.HasPrefix(r.Path, "/v1/operations/") {
			n++
		}
	}
	return n
}

// interruptCreate runs the CLI with args, and sends Ctrl-C while it waits
// for the create. It returns the exit code.
func (h *harness) interruptCreate(args ...string) int {
	h.t.Helper()
	h.srv.OpPolls = 1 << 30 // the create does not end
	done := make(chan int, 1)
	go func() { done <- h.run(args...) }()
	waitUntil(h.t, "the CLI waits for the create", func() bool { return h.operationPolls() > 0 && h.signal(os.Interrupt) })
	return <-done
}

// TestCreateInterrupted checks that Ctrl-C cancels the create on the
// daemon, and that run does not attach after it.
func TestCreateInterrupted(t *testing.T) {
	for _, cmd := range []string{"create", "run"} {
		t.Run(cmd, func(t *testing.T) {
			h := newHarness(t)
			ws := h.workspace("app")
			if code := h.interruptCreate(cmd, "claude", ws); code != exitInterrupted {
				t.Errorf("exit %d, want %d", code, exitInterrupted)
			}
			if !strings.Contains(h.errs(), "Cancelling the create of sandbox claude-app.") ||
				!strings.Contains(h.errs(), "Error: the create was cancelled, and sandbox claude-app was removed\n") {
				t.Errorf("stderr = %q", h.errs())
			}
			h.srv.Lock()
			defer h.srv.Unlock()
			if len(h.srv.Sandboxes) != 0 || len(h.srv.Execs) != 0 {
				t.Errorf("%d sandboxes and %d sessions stay", len(h.srv.Sandboxes), len(h.srv.Execs))
			}
		})
	}
}

// TestCreateInterruptedOldDaemon checks the message for a daemon that
// cannot cancel a create.
func TestCreateInterruptedOldDaemon(t *testing.T) {
	h := newHarness(t)
	h.srv.NoCreateCancel = true
	if code := h.interruptCreate("create", "claude", h.workspace("app"), "--name", "box"); code != exitSandpit {
		t.Errorf("exit %d, want 125", code)
	}
	if !strings.Contains(h.errs(), "Error: the create of sandbox box continues, because the daemon did not cancel it: ") ||
		!strings.Contains(h.errs(), "Hint: If you do not need the sandbox, remove it with: sandpit rm -f box") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// testApp returns an app and a client for the fake daemon of h.
func (h *harness) testApp() (*app, *client.Client) {
	h.t.Helper()
	d := h.deps()
	c, err := d.NewClient(h.srv.Host())
	if err != nil {
		h.t.Fatal(err)
	}
	return newApp(d), c
}

// TestCancelCreateResults checks the message after a cancel when the
// create ended before, and when the sandbox stays.
func TestCancelCreateResults(t *testing.T) {
	h := newHarness(t)
	a, c := h.testApp()
	op, err := c.CreateSandbox(t.Context(), api.SandboxCreate{Agent: "shell", Name: ptr("box")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(t.Context(), op.Id); err != nil {
		t.Fatal(err)
	}
	if err := a.cancelCreate(t.Context(), c, op, "box"); err == nil || err.Error() != "the create of sandbox box completed before the cancel" {
		t.Errorf("err = %v", err)
	}
	// The sandbox existed before the create.
	h.srv.Lock()
	h.srv.Operations["op-x"] = &api.Operation{Id: "op-x", Kind: api.OperationKindSandboxCreate, Target: op.Target, State: api.OperationStateFailed,
		Error: &api.Error{Code: "conflict", Message: "the operation was cancelled"}}
	h.srv.Unlock()
	op.Id = "op-x"
	if err := a.cancelCreate(t.Context(), c, op, ""); err == nil || err.Error() != "the create was cancelled. Sandbox box stays, in the state running" {
		t.Errorf("err = %v", err)
	}
}

// TestInterruptCreateRequest checks Ctrl-C before the daemon answers the
// create request: the first one cancels the create after the answer, and the
// second one stops the wait for the answer.
func TestInterruptCreateRequest(t *testing.T) {
	for _, signals := range []int{1, 2} {
		h := newHarness(t)
		h.srv.OpPolls = 1 << 30
		a, c := h.testApp()
		h.srv.Lock() // the daemon does not answer
		done := make(chan error, 1)
		go func() {
			_, err := a.runCreateOp(t.Context(), c, api.SandboxCreate{Agent: "shell", Name: ptr("box")}, nil)
			done <- err
		}()
		waitUntil(t, "the CLI waits for a signal", func() bool { return h.signal(os.Interrupt) })
		want := "the create was cancelled, and sandbox box was removed"
		if signals == 2 {
			want = "the daemon did not answer the create request"
			waitUntil(t, "the CLI waits for the second signal", func() bool {
				h.mu.Lock()
				n := len(h.notif)
				h.mu.Unlock()
				return n == 2 && h.signal(os.Interrupt)
			})
			err := <-done
			h.srv.Unlock()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want %q", err, want)
			}
			continue
		}
		h.srv.Unlock()
		if err := <-done; err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
