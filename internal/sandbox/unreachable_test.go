package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// lose removes the runtime files of a running sandbox, as a cleanup of
// temporary files does.
func (te *testEnv) lose(id string) {
	te.drv.mu.Lock()
	defer te.drv.mu.Unlock()
	te.drv.boxes[id].lost = true
}

// TestUnreachableHelper checks a sandbox whose helper runs with no runtime
// files. A new daemon cannot connect to it: the daemon stops the helper, and
// the next start works.
func TestUnreachableHelper(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "lost"), Start: true})
	te.lose(sb.ID)
	// The connections of this daemon still work.
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("state = %s", got.State)
	}
	te.reopen()
	eventually(t, "the stop after the restart of the daemon", func() bool { return te.get(sb.ID).State == StateStopped })
	if st, _ := te.drv.Status(context.Background(), sb.ID); st.State != backend.StateStopped {
		t.Errorf("the helper still runs")
	}
	te.drv.mu.Lock()
	te.drv.boxes[sb.ID].lost = false
	te.drv.mu.Unlock()
	te.mustOp(te.m.Start(context.Background(), sb.ID))
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Errorf("state after the start = %s", got.State)
	}

	// The connections of a running daemon end: the sandbox stops, and the
	// daemon does not try to connect without an end.
	te.lose(sb.ID)
	te.drv.dropConns(sb.ID)
	eventually(t, "the stop of the sandbox", func() bool { return te.get(sb.ID).State == StateStopped })
	if got := te.get(sb.ID); !strings.Contains(got.Error, "another program removed its runtime files") {
		t.Errorf("error = %q", got.Error)
	}
}

// TestUnreachableAtStart checks that the stop of the unreachable helpers
// does not delay the start of the daemon. A stop can take 10 seconds.
func TestUnreachableAtStart(t *testing.T) {
	te := newTestEnv(t)
	var ids []string
	for _, name := range []string{"one", "two", "three"} {
		sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, name), Start: true})
		ids = append(ids, sb.ID)
		te.lose(sb.ID)
	}
	block := make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	t.Cleanup(release)
	te.drv.mu.Lock()
	te.drv.stopBlock = block
	te.drv.mu.Unlock()
	opened := make(chan struct{})
	go func() {
		te.reopen()
		close(opened)
	}()
	select {
	case <-opened:
	case <-time.After(20 * time.Second):
		release()
		<-opened
		t.Fatal("the start of the daemon waits for the stop of the helpers")
	}
	for _, id := range ids {
		if got := te.get(id); got.State != StateStopping {
			t.Errorf("state after the start of the daemon = %s", got.State)
		}
	}
	// The user can start a sandbox at once: the start waits for the stop.
	op, err := te.m.Start(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	release()
	for _, id := range ids[1:] {
		eventually(t, "the stop of a helper", func() bool { return te.get(id).State == StateStopped })
	}
	if op = te.wait(op); op.State != OpSucceeded {
		t.Errorf("the start: %+v", op)
	}
}

// TestUnreachableStartAgain checks a sandbox that the last daemon stopped for
// an operation, for example a recreate, and whose helper runs with no runtime
// files. The daemon stops the helper, and starts the sandbox again.
func TestUnreachableStartAgain(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "again"), Start: true})
	te.lose(sb.ID)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.editState(sb.ID, func(sb *Sandbox, _ *agentState) { sb.State, sb.StartAgain = StateStopping, true })
	// The next start of the helper makes new runtime files.
	te.drv.mu.Lock()
	te.drv.onStart = func(id string) {
		te.drv.mu.Lock()
		defer te.drv.mu.Unlock()
		te.drv.boxes[id].lost = false
	}
	te.drv.mu.Unlock()
	te.open(te.options())
	eventually(t, "the start after the stop", func() bool { return te.get(sb.ID).State == StateRunning })
	if got := te.get(sb.ID); got.StartAgain || te.drv.startCount(sb.ID) != 2 {
		t.Errorf("the mark is %v after %d starts", got.StartAgain, te.drv.startCount(sb.ID))
	}
}

// TestUnreachableLook checks that a helper that ends does not count as
// unreachable: it can look so for a moment, before its process ends.
func TestUnreachableLook(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "end"), Start: true})
	te.drv.mu.Lock()
	te.drv.boxes[sb.ID].ending = true
	te.drv.mu.Unlock()
	te.drv.dropConns(sb.ID)
	eventually(t, "the stop of the sandbox", func() bool { return te.get(sb.ID).State == StateStopped })
	if got := te.get(sb.ID); got.Error != "the sandbox stopped" {
		t.Errorf("error = %q", got.Error)
	}
}

// TestUnreachableStopFails checks the text when the helper does not stop.
func TestUnreachableStopFails(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "stays"), Start: true})
	te.lose(sb.ID)
	te.drv.mu.Lock()
	te.drv.stopErrs = 1
	te.drv.mu.Unlock()
	te.reopen()
	eventually(t, "the error state", func() bool { return te.get(sb.ID).State == StateError })
	if got := te.get(sb.ID); !strings.Contains(got.Error, "sandpit stop "+sb.Name) {
		t.Errorf("error = %q", got.Error)
	}
	te.mustOp(te.m.Stop(t.Context(), sb.ID, time.Second))
	if got := te.get(sb.ID); got.State != StateStopped || got.Error != "" {
		t.Errorf("after the stop: %s, %q", got.State, got.Error)
	}
}

// TestEarlierRuntimeFolder checks the runtime folder of an earlier version:
// no sandbox can share it, because it can hold the sockets of a daemon and
// of sandboxes that still run, and the tmpfs volumes in it go with their
// sandbox.
func TestEarlierRuntimeFolder(t *testing.T) {
	te := newTestEnv(t)
	earlier := filepath.Join(t.TempDir(), "sandpit-501")
	te.paths.Earlier = []string{earlier, filepath.Join(t.TempDir(), "none")}
	const id = "0123456789ab"
	volume := filepath.Join(earlier, kitTmpfsDir, id, "vol")
	if err := os.MkdirAll(volume, 0o700); err != nil {
		t.Fatal(err)
	}
	te.reopen()
	if xerr := te.m.impl.checkProtected(volume); xerr == nil {
		t.Error("a sandbox can share the earlier runtime folder")
	}
	te.m.impl.dropTmpfs(t.Context(), id)
	if _, err := os.Lstat(filepath.Dir(volume)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the tmpfs volumes stay: %v", err)
	}
}

// TestLockedDisk checks the errors when another process uses the disk of a
// sandbox: they name the process, and tell what to do.
func TestLockedDisk(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "locked")})
	locked := &vmmconf.LockedError{PID: 4711}
	te.drv.mu.Lock()
	te.drv.startErr, te.drv.removeErr = locked, locked
	te.drv.mu.Unlock()
	check := func(what string, op *Operation, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		op = te.wait(op)
		if op.Err == nil || op.Err.Code != CodeConflict || !strings.Contains(op.Err.Message, "the process 4711") || !strings.Contains(op.Err.Hint, "kill 4711") {
			t.Errorf("%s: %+v", what, op.Err)
		}
	}
	op, err := te.m.Start(t.Context(), sb.ID)
	check("the start", op, err)
	op, err = te.m.Remove(t.Context(), sb.ID, true)
	check("the removal", op, err)
	// The rules and the secrets are gone, so only another removal is possible.
	if got := te.get(sb.ID); got.State != StateError || got.Repair != RepairRemove {
		t.Errorf("after the removal: %s, repair %q", got.State, got.Repair)
	}
	te.drv.mu.Lock()
	te.drv.startErr, te.drv.removeErr = nil, nil
	te.drv.mu.Unlock()
	te.mustOp(te.m.Remove(t.Context(), sb.ID, true))
}
