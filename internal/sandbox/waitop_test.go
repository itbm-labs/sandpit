package sandbox

import (
	"context"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/waittest"
)

// waitCall calls WaitOperation in a goroutine.
func waitCall(ctx context.Context, te *testEnv, id string, revision int64) <-chan *Operation {
	out := make(chan *Operation, 1)
	go func() {
		op, err := te.m.WaitOperation(ctx, id, revision, time.Minute)
		if err != nil {
			te.t.Errorf("WaitOperation: %v", err)
		}
		out <- op
	}()
	return out
}

func recvOp(t *testing.T, what string, c <-chan *Operation) *Operation {
	t.Helper()
	select {
	case op := <-c:
		if op == nil {
			t.Fatalf("%s: no operation", what)
		}
		return op
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: the wait did not end", what)
		return nil
	}
}

func TestWaitOperation(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	steps := make(chan func(op *Operation))
	op, err := te.m.RunHostOp(OpSecretLogin, "global/anthropic", func(_ context.Context, op *Operation) error {
		for f := range steps {
			f(op)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	progress := func(text string) {
		steps <- func(op *Operation) { te.m.impl.progress(op.ID, "")(text) }
	}

	// The first call has no revision, so it answers at once. The operation
	// can still be pending.
	last := recvOp(t, "the first call", waitCall(ctx, te, op.ID, 0))
	if last.Revision < 1 {
		t.Fatalf("revision %d, want 1 or more", last.Revision)
	}
	for last.State == OpPending {
		last = recvOp(t, "the start", waitCall(ctx, te, op.ID, last.Revision))
	}

	// A change of the progress text ends the wait. The change comes before
	// the call, or during the call.
	progress("step 1")
	next := recvOp(t, "a change before the call", waitCall(ctx, te, op.ID, last.Revision))
	if next.Progress != "step 1" || next.Revision <= last.Revision {
		t.Fatalf("got %q with the revision %d after %d", next.Progress, next.Revision, last.Revision)
	}
	last = next
	c := waitCall(ctx, te, op.ID, last.Revision)
	progress("step 2")
	if next = recvOp(t, "a change during the call", c); next.Progress != "step 2" {
		t.Fatalf("got %q, want step 2", next.Progress)
	}
	last = next

	// The same text again is no change, and the wait ends at its time limit.
	progress("step 2")
	start := time.Now()
	got, err := te.m.WaitOperation(ctx, op.ID, last.Revision, 50*time.Millisecond)
	if err != nil || got.Revision != last.Revision {
		t.Fatalf("no change: %+v, %v", got, err)
	}
	if d := time.Since(start); d < 50*time.Millisecond-waittest.ClockStep {
		t.Errorf("the wait ended after %s, want 50 ms", d)
	}

	// The login is a change, and the event stream does not show it.
	c = waitCall(ctx, te, op.ID, last.Revision)
	if err := te.m.SetOperationLogin(op.ID, testLogin()); err != nil {
		t.Fatal(err)
	}
	if next = recvOp(t, "the login", c); next.Login == nil {
		t.Fatal("the wait ended with no login")
	}
	last = next

	// The end of the context ends the wait with the operation as it is.
	cctx, cancel := context.WithCancel(ctx)
	c = waitCall(cctx, te, op.ID, last.Revision)
	cancel()
	if got := recvOp(t, "a cancelled call", c); got.Revision != last.Revision {
		t.Errorf("a cancelled call gave the revision %d, want %d", got.Revision, last.Revision)
	}

	// The end of the operation ends all waits, and each later call answers
	// at once.
	c1, c2 := waitCall(ctx, te, op.ID, last.Revision), waitCall(ctx, te, op.ID, last.Revision)
	close(steps)
	for _, c := range []<-chan *Operation{c1, c2} {
		if last = recvOp(t, "the end", c); last.State != OpSucceeded {
			t.Fatalf("state %s, want %s", last.State, OpSucceeded)
		}
	}
	if got := recvOp(t, "after the end", waitCall(ctx, te, op.ID, last.Revision)); got.State != OpSucceeded {
		t.Errorf("state %s after the end", got.State)
	}
	if got := recvOp(t, "a revision that is too large", waitCall(ctx, te, op.ID, 1<<40)); got.State != OpSucceeded {
		t.Errorf("state %s", got.State)
	}

	_, err = te.m.WaitOperation(ctx, "op-none", 0, time.Minute)
	wantCode(t, err, CodeNotFound)
}

// TestWaitOperationJoinsProgress checks that a client that follows an
// operation with many changes of its progress text gets some answers in a
// second, and not one for each change.
func TestWaitOperationJoinsProgress(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	const changes = 2000
	op, err := te.m.RunHostOp(OpTemplateSave, "box", func(_ context.Context, op *Operation) error {
		p := te.m.impl.progress(op.ID, "")
		for i := range changes {
			p(time.Duration(i).String())
			if i%10 == 0 {
				time.Sleep(time.Millisecond)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	calls := 0
	for rev := int64(0); op.FinishedAt.IsZero(); rev = op.Revision {
		if op, err = te.m.WaitOperation(ctx, op.ID, rev, time.Minute); err != nil {
			t.Fatal(err)
		}
		calls++
	}
	// The first answer, the start and the end come at once.
	if most := 4 + int(time.Since(start)/opProgressGap); calls > most {
		t.Errorf("%d answers for %d changes in %s, want at most %d", calls, changes, time.Since(start), most)
	}
}
