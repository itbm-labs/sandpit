package sandbox

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/ownership"
)

func (d *fakeDriver) takeGiveBacks() []giveBackCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.giveBacks
	d.giveBacks = nil
	return out
}

func (d *fakeDriver) setOwned(r ownership.Report) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.owned = r
}

// A stop and a remove give the files of guest root back, in the folders that
// the sandbox can write, and only files that are newer than the first sandbox
// with the folder.
func TestGiveBack(t *testing.T) {
	bg := context.Background()
	te := newTestEnv(t)
	ws, extra, ro := realTempDir(t), realTempDir(t), realTempDir(t)
	first := te.create(CreateRequest{Agent: "shell", Workspace: ws})
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Start: true, Mounts: []backend.Mount{
		{Source: extra, Destination: guestPath(extra)}, {Source: ro, Destination: guestPath(ro), ReadOnly: true}}, Shadows: []string{"node_modules"}})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	te.drv.takeGiveBacks()
	// With no time, the history misses the conversations, and the remove
	// warns about them.
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	calls := te.drv.takeGiveBacks()
	if len(calls) != 1 {
		t.Fatalf("calls at the stop: %+v", calls)
	}
	c := calls[0]
	if !slices.Equal(c.paths, []string{ws, extra}) || !c.o.RootOnly || c.o.DryRun || c.o.Timeout != giveBackStopLimit ||
		!slices.Equal(c.o.Skip, []string{filepath.Join(ws, "node_modules")}) {
		t.Errorf("call %+v", c)
	}
	if d := first.CreatedAt.Sub(c.o.Since); d <= 0 || d > sb.CreatedAt.Sub(first.CreatedAt)+2e9 {
		t.Errorf("files from %v on, the first sandbox is from %v", c.o.Since, first.CreatedAt)
	}

	// The files of a database belong to another guest user. Another sandbox
	// can use them, so only the last remove tells about them.
	te.drv.setOwned(ownership.Report{Other: 7, OtherPaths: []string{ws + "/db\x1b[2J"}})
	op := te.mustOp(te.m.Remove(bg, sb.Name, false))
	if op.Sandbox != nil {
		t.Errorf("warnings with a second sandbox: %q", op.Sandbox.Warnings)
	}
	op = te.mustOp(te.m.Remove(bg, first.Name, false))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 1 {
		t.Fatalf("no warning: %+v", op.Sandbox)
	}
	w := op.Sandbox.Warnings[0]
	if !strings.HasPrefix(w, "7 files in "+ws+" belong to other users of the sandbox, for example "+ws+"/db") || strings.Contains(w, "\x1b") ||
		!strings.HasSuffix(w, "To take them, run: sandpit fix-ownership "+ws) {
		t.Errorf("warning %q", w)
	}

	// In review mode, the sandbox writes nothing in the folder.
	te.drv.takeGiveBacks()
	rev := te.create(CreateRequest{Agent: "shell", Workspace: ws, Mode: ModeReview})
	te.mustOp(te.m.Remove(bg, rev.Name, false))
	if calls := te.drv.takeGiveBacks(); len(calls) != 0 {
		t.Errorf("calls in review mode: %+v", calls)
	}
}

// The remove of a worktree takes also the files of the other guest users: the
// user could not delete the folder.
func TestGiveBackWorktree(t *testing.T) {
	te, gd := newGitEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: gd.repo, Worktree: "feat/own"})
	te.drv.takeGiveBacks()
	te.mustOp(te.m.RemoveWithWorktree(context.Background(), sb.Name, false))
	calls := te.drv.takeGiveBacks()
	if len(calls) != 2 || !slices.Equal(calls[1].paths, []string{sb.Workspace}) || calls[1].o.RootOnly || !calls[1].o.Since.IsZero() {
		t.Fatalf("calls %+v", calls)
	}
}
