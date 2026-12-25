package sandbox

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
)

// onQuiesce runs f when the guest of the sandbox id ends its processes. f tells
// if all processes ended.
func (te *testEnv) onQuiesce(id string, f func() bool) {
	g := te.drv.guest(id)
	g.mu.Lock()
	g.quiesce = f
	g.mu.Unlock()
}

// The agent makes a commit when it gets the SIGTERM of the stop. The stop, the
// save of a template and the forced remove bring it to the host.
func TestCloneCommitDuringStop(t *testing.T) {
	for name, stop := range map[string]func(te *testEnv) *Operation{
		"stop":   func(te *testEnv) *Operation { return te.mustOp(te.m.Stop(bg, "cl", time.Second)) },
		"remove": func(te *testEnv) *Operation { return te.mustOp(te.m.Remove(bg, "cl", true)) },
	} {
		t.Run(name, func(t *testing.T) {
			te, d := newGitEnv(t)
			clone := startClone(te, d, "cl")
			id := te.get("cl").ID
			late := ""
			te.onQuiesce(id, func() bool {
				if s := te.get("cl").State; s != StateStopping {
					t.Errorf("the state is %s when the processes end", s)
				}
				late = commit(t, clone, "late")
				return true
			})
			op := stop(te)
			if got := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "sandpit-cl/main")); late == "" || got != late {
				t.Errorf("the host has the commit %s, want %s", got, late)
			}
			if name == "stop" {
				if c := te.get("cl").Clone; c.Unknown() || c.UnmergedCommits != 1 || c.Lost() != "" {
					t.Errorf("clone %+v", c)
				}
			} else if op.Sandbox == nil || slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool { return strings.Contains(w, "could not check") }) {
				t.Errorf("remove %+v", op.Sandbox)
			}
		})
	}
}

// When the processes cannot end before the check, the numbers can be too small.
func TestStopCheckNotLast(t *testing.T) {
	te, d := newGitEnv(t)
	clone := startClone(te, d, "cl")
	one := commit(t, clone, "one")
	id := te.get("cl").ID
	check := func(what string, want bool) {
		t.Helper()
		te.mustOp(te.m.Stop(bg, "cl", time.Second))
		if c := te.get("cl").Clone; c.Unknown() != want || c.CheckedAt.IsZero() || c.UnmergedCommits != 1 {
			t.Errorf("%s: unknown %v, clone %+v", what, c.Unknown(), c)
		}
		te.mustOp(te.m.Start(bg, "cl"))
	}
	te.onQuiesce(id, func() bool { return false })
	check("a process does not end", true)
	te.onQuiesce(id, nil)
	check("all processes ended", false)
	g := te.drv.guest(id)
	g.setForward([]string{guestproto.FeaturePortForward}, nil)
	te.mustOp(te.m.Stop(bg, "cl", time.Second))
	te.mustOp(te.m.Start(bg, "cl"))
	check("an older guest agent", true)
	if got := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "sandpit-cl/main")); got != one {
		t.Errorf("the commit on the host: %s", got)
	}
}

// A check that a client asks for while the sandbox stops waits for the check
// of the stop, and does not change its result.
func TestCloneCheckDuringStop(t *testing.T) {
	te, d := newGitEnv(t)
	clone := startClone(te, d, "cl")
	type result struct {
		sb  *Sandbox
		err error
	}
	done := make(chan result, 1)
	te.onQuiesce(te.get("cl").ID, func() bool {
		commit(t, clone, "late")
		go func() {
			sb, err := te.m.CheckClone(bg, "cl")
			done <- result{sb, err}
		}()
		time.Sleep(100 * time.Millisecond)
		return true
	})
	te.mustOp(te.m.Stop(bg, "cl", time.Second))
	var r result
	select {
	case r = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the check during the stop did not end")
	}
	if r.err != nil || r.sb.State != StateStopped || r.sb.Clone.Unknown() || r.sb.Clone.UnmergedCommits != 1 {
		t.Fatalf("the check during the stop: %+v, %v", r.sb, r.err)
	}
	if c := te.get("cl").Clone; c.Unknown() {
		t.Errorf("after the stop: %+v", c)
	}
}

// The stop of a sandbox in review mode counts the changes after the end of the
// processes, also when a scan holds the review lock.
func TestReviewCheckAtStop(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	if r := te.get(sb.Name).Review; r == nil || !r.Unchecked {
		t.Fatalf("a running sandbox: %+v", r)
	}
	te.mi.mu.Lock()
	e := te.mi.byID[sb.ID]
	te.mi.mu.Unlock()
	te.onQuiesce(sb.ID, func() bool {
		u.file("late.txt", "late\n")
		// The lock is not free when the compare ends: a scan has it.
		if err := lockReview(bg, e); err != nil {
			t.Error(err)
		}
		time.AfterFunc(reviewLockWait+500*time.Millisecond, func() { unlockReview(e) })
		return true
	})
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	r := te.get(sb.Name).Review
	if r.Pending != 1 || r.Unchecked || r.CheckedAt.IsZero() {
		t.Fatalf("after the stop: %+v", r)
	}
	te.reopen()
	if got := te.get(sb.Name).Review; got.Pending != 1 || got.Unchecked {
		t.Errorf("after a restart of the daemon: %+v", got)
	}

	// The start and a stop with no check.
	te.mustOp(te.m.Start(bg, sb.Name))
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	if r := te.get(sb.Name).Review; !r.Unchecked || r.Pending != 1 {
		t.Fatalf("after a kill: %+v", r)
	}
	op := te.mustOp(te.m.Remove(bg, sb.Name, false))
	want := "At the last check, sandbox claude-proj had 1 change in review mode that you did not apply, and it can have more: Sandpit could not check it before the remove."
	if op.Sandbox == nil || !slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool { return strings.HasPrefix(w, want) }) {
		t.Errorf("remove %+v", op.Sandbox)
	}
}

// When the stop cannot count the changes, or cannot store the number, the state
// tells it.
func TestReviewStopWithNoCount(t *testing.T) {
	te := newTestEnv(t, withReviewReader)
	sb, _, u := reviewBox(te, "proj")
	u.file("a.txt", "agent\n")
	te.onQuiesce(sb.ID, func() bool {
		u.set(func(u *fakeUpper) { u.listFail = "the disk has an error" })
		return true
	})
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	if r := te.get(sb.Name).Review; !r.Unchecked {
		t.Fatalf("after a stop with no count: %+v", r)
	}
	// A diff of the stopped sandbox is the last check.
	u.set(func(u *fakeUpper) { u.listFail = "" })
	if _, err := te.m.Diff(context.Background(), sb.Name, DiffOptions{Paths: []string{"b.txt"}}); err != nil {
		t.Fatal(err)
	}
	if r := te.get(sb.Name).Review; !r.Unchecked {
		t.Errorf("a diff of one path is no check: %+v", r)
	}
	if _, err := te.m.Diff(context.Background(), sb.Name, DiffOptions{}); err != nil {
		t.Fatal(err)
	}
	if r := te.get(sb.Name).Review; r.Unchecked || r.Pending != 1 {
		t.Errorf("after a diff of the stopped sandbox: %+v", r)
	}
	// An apply of a part keeps the number of the rest.
	if _, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{}); err != nil {
		t.Fatal(err)
	}
	if r := te.get(sb.Name).Review; r.Unchecked || r.Pending != 0 {
		t.Errorf("after an apply: %+v", r)
	}
	if w := reviewRemoveWarning(&Sandbox{Name: "x", Mode: ModeReview, Review: &review.State{Unchecked: true}}); !strings.Contains(w, "could not count the changes of sandbox x") {
		t.Errorf("warning %q", w)
	}
	if w := reviewRemoveWarning(&Sandbox{Name: "x", Mode: ModeReview, Review: &review.State{}}); w != "" {
		t.Errorf("warning %q", w)
	}
}
