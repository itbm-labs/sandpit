package sandbox

import (
	"context"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// fakeBoot are the boot steps of the fake guest. A nil fakeBoot is a guest
// that is ready.
type fakeBoot struct {
	// done closes when the boot steps end.
	done chan struct{}
	// step is the name of the boot step in the health answers. An older
	// guest agent has none.
	step string
	// old makes the guest run a request also when its client went away, as
	// an older guest agent does.
	old bool
}

func (b *fakeBoot) ready() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

func (b *fakeBoot) stepName() string {
	if b == nil || b.ready() {
		return ""
	}
	return b.step
}

// wait waits for the end of the boot steps. It returns false when the
// request must not run.
func (b *fakeBoot) wait(req guestproto.Request, st net.Conn) bool {
	switch {
	case b == nil, req.Op == guestproto.OpHello, req.Op == guestproto.OpHealth, req.Op == guestproto.OpShutdown:
		return true
	case b.old:
		<-b.done
		return true
	}
	gone := make(chan struct{})
	go func() {
		if _, err := st.Read(make([]byte, 1)); err == io.EOF {
			close(gone)
		}
	}()
	select {
	case <-b.done:
		_ = st.SetReadDeadline(time.Now())
		return true
	case <-gone:
		return false
	}
}

// TestStartWaitsForGuest checks that a create and a start end when the
// guest is ready, and that the progress tells what the guest does.
func TestStartWaitsForGuest(t *testing.T) {
	for _, tt := range []struct {
		name, step, want string
		old              bool
	}{
		{name: "new guest", step: "install the Sandpit CA\x1b[2J", want: "waiting for the guest: install the Sandpit CA"},
		{name: "old guest", old: true, want: "waiting for the guest"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			te := newTestEnv(t)
			boot := &fakeBoot{done: make(chan struct{}), step: tt.step, old: tt.old}
			te.drv.boot = boot
			op, err := te.m.Create(context.Background(), CreateRequest{Agent: "shell", Name: "box", Start: true})
			if err != nil {
				t.Fatal(err)
			}
			eventually(t, "the progress of the wait", func() bool {
				o, err := te.m.Operation(op.ID)
				if err != nil {
					t.Fatal(err)
				}
				if o.State != OpPending && o.State != OpRunning {
					t.Fatalf("the create ended before the guest was ready: %+v", o)
				}
				return strings.HasPrefix(o.Progress, tt.want) && !strings.ContainsRune(o.Progress, 0x1b)
			})
			if sb := te.get("box"); sb.State != StateRunning {
				t.Errorf("state %s while the guest boots, want running", sb.State)
			}
			close(boot.done)
			te.mustOp(op, nil)
			te.mustOp(te.m.Stop(context.Background(), "box", time.Second))
			te.mustOp(te.m.Start(context.Background(), "box"))
		})
	}
}

// TestStopWhileGuestBoots checks that a stop does not wait for a guest that
// is not ready, and that the start then fails with the reason.
func TestStopWhileGuestBoots(t *testing.T) {
	te := newTestEnv(t)
	te.drv.boot = &fakeBoot{done: make(chan struct{}), step: "x"}
	te.mi.startTimeout = time.Minute
	op, err := te.m.Create(context.Background(), CreateRequest{Agent: "shell", Name: "box", Start: true})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "a running sandbox", func() bool { return te.get("box").State == StateRunning })
	te.mustOp(te.m.Stop(context.Background(), "box", time.Second))
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil || o.Err.Message != "sandbox box did not get ready: the sandbox stopped" {
		t.Fatalf("the create after a stop: %+v, %+v", o, o.Err)
	}
	if sb := te.get("box"); sb.State != StateStopped {
		t.Errorf("state %s, want stopped", sb.State)
	}
}

// TestGuestNotReady checks the start limit: the start ends with no error,
// because the sandbox runs, and the next commands report the problem.
func TestGuestNotReady(t *testing.T) {
	te := newTestEnv(t)
	te.mi.startTimeout = 200 * time.Millisecond
	boot := &fakeBoot{done: make(chan struct{}), step: "prepare the \x1b[31magent user"}
	te.drv.boot = boot
	sb := te.create(CreateRequest{Agent: "shell", Name: "box", Start: true})
	ctx := context.Background()
	exec := ExecRequest{Cmd: []string{"touch", "x"}, Detach: true}
	check := func(what string, err error) {
		t.Helper()
		e := wantCode(t, err, CodeUnavailable)
		want := `sandbox box is not ready after 200ms: the guest is still at the step "prepare the`
		if !strings.HasPrefix(e.Message, want) || strings.ContainsRune(e.Message, 0x1b) || !strings.Contains(e.Hint, "sandpit logs box") {
			t.Errorf("%s: %q, hint %q", what, e.Message, e.Hint)
		}
	}
	_, err := te.m.Exec(ctx, "box", exec)
	check("exec", err)
	_, err = te.m.Attach(ctx, sb.ID+"."+guestproto.AgentExecID)
	check("attach", err)
	_, err = te.m.CopyFrom(ctx, "box", "/x", false)
	check("copy", err)

	// A client that goes away gets the error of its context.
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := te.m.Exec(cctx, "box", exec); err == nil {
		t.Error("an exec of a client that went away worked")
	}
	// The short limit was for the guest that is not ready.
	te.mi.startTimeout = time.Minute
	close(boot.done)
	if _, err := te.m.Exec(ctx, "box", exec); err != nil {
		t.Fatalf("exec after the boot steps: %v", err)
	}
	// The daemon sends no command before the guest is ready.
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpExecStart)); n != 1 {
		t.Errorf("the guest got %d commands, want 1", n)
	}
}

// TestReconnectReady checks that a new daemon finds that the guest of a
// running sandbox is ready.
func TestReconnectReady(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "box", Start: true})
	te.reopen()
	var err error
	eventually(t, "an exec after the restart of the daemon", func() bool {
		_, err = te.m.Exec(context.Background(), "box", ExecRequest{Cmd: []string{"true"}, Detach: true})
		return err == nil
	})
	if ops := te.drv.guest(sb.ID).ops(guestproto.OpExecStatus); !slices.ContainsFunc(ops, func(r guestproto.Request) bool { return r.TimeoutMS > 0 }) {
		t.Error("the daemon did not check that the guest is ready")
	}
}
