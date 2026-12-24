package sandbox

import (
	"context"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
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
	if got := te.get(sb.ID); got.State != StateStopped {
		t.Errorf("state after the restart of the daemon = %s", got.State)
	}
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
}
