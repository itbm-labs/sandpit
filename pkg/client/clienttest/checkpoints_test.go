package clienttest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestCheckpoints(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workspace: ptr("/w"), Mode: api.Direct})
	srv.AddSandbox(api.Sandbox{Name: "clone", Agent: "claude", Workspace: ptr("/w"), Mode: api.Clone, State: api.SandboxStateStopped})

	list, err := c.ListCheckpoints(ctx, "box")
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("empty list = %+v, %v", list, err)
	}
	wait := func(op *api.Operation, err error) *api.Operation {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if op, err = c.Wait(ctx, op.Id); err != nil {
			t.Fatal(err)
		}
		return op
	}
	op := wait(c.CreateCheckpoint(client.WithIdempotencyKey(ctx, "k1"), "box", api.CheckpointCreate{Name: ptr("good")}))
	if op.Kind != api.OperationKindCheckpointCreate || op.Checkpoint == nil || op.Checkpoint.Disk == nil || op.Checkpoint.Workspace == nil ||
		op.Checkpoint.Reason != api.CheckpointReasonManual || *op.Checkpoint.Name != "good" {
		t.Errorf("operation = %+v", op)
	}
	if r := srv.RequestsTo("POST", "/v1/sandboxes/box/checkpoints"); len(r) != 1 || r[0].Header.Get("Idempotency-Key") != "k1" {
		t.Errorf("requests = %+v", r)
	}
	_, err = c.CreateCheckpoint(ctx, "box", api.CheckpointCreate{Name: ptr("good")})
	if !client.IsConflict(err) {
		t.Errorf("a second checkpoint with the name: %v", err)
	}
	if _, err = c.CreateCheckpoint(ctx, "clone", api.CheckpointCreate{Parts: &[]api.CheckpointPart{api.CheckpointPartWorkspace}}); err == nil {
		t.Error("a checkpoint of the workspace in clone mode gives no error")
	}
	if op := wait(c.CreateCheckpoint(ctx, "clone", api.CheckpointCreate{})); op.Checkpoint.Workspace != nil {
		t.Errorf("checkpoint = %+v", op.Checkpoint)
	}

	cp, err := c.GetCheckpoint(ctx, "box", client.CheckpointLatest)
	if err != nil || cp.Id != op.Checkpoint.Id {
		t.Errorf("latest = %+v, %v", cp, err)
	}
	if _, err := c.GetCheckpoint(ctx, "box", "a/b"); !client.IsNotFound(err) {
		t.Errorf("unknown checkpoint: %v", err)
	}
	op = wait(c.RestoreCheckpoint(ctx, "box", "good", api.CheckpointRestore{}))
	if op.Checkpoint == nil || op.Checkpoint.Reason != api.CheckpointReasonRestore || op.Checkpoint.Id == cp.Id {
		t.Errorf("operation = %+v", op)
	}
	if list, err = c.ListCheckpoints(ctx, "box"); err != nil || len(list) != 2 {
		t.Errorf("list = %+v, %v", list, err)
	}
	if sb, err := c.GetSandbox(ctx, "box"); err != nil || sb.Checkpoints == nil || *sb.Checkpoints != 2 {
		t.Errorf("sandbox = %+v, %v", sb, err)
	}

	srv.SetCheckpointDiff(api.CheckpointDiff{
		Disk:      &api.CheckpointChanges{Changes: []api.CheckpointChange{{Path: "/etc/x", Kind: api.CheckpointChangeKindAdded}}},
		Workspace: &api.CheckpointChanges{Changes: []api.CheckpointChange{}},
		Patch:     ptr("diff --git"),
	})
	d, err := c.DiffCheckpoint(ctx, "box", "good", nil)
	if err != nil || d.From != cp.Id || d.To != client.CheckpointCurrent || d.Disk == nil || d.Patch != nil {
		t.Errorf("diff = %+v, %v", d, err)
	}
	d, err = c.DiffCheckpoint(ctx, "box", "good", &api.DiffCheckpointParams{To: ptr(op.Checkpoint.Id), Patch: ptr(true), Parts: &[]api.CheckpointPart{api.CheckpointPartWorkspace}})
	if err != nil || d.To != op.Checkpoint.Id || d.Disk != nil || d.Patch == nil {
		t.Errorf("diff = %+v, %v", d, err)
	}

	if gone, err := c.RemoveCheckpoint(ctx, "box", "good"); err != nil || gone.Id != cp.Id {
		t.Errorf("removed %+v, %v", gone, err)
	}
	if _, err := c.RemoveCheckpoint(ctx, "box", "good"); !client.IsNotFound(err) {
		t.Errorf("second remove: %v", err)
	}
	srv.SetFailCheckpoint(&api.Error{Code: "unavailable", Message: "no space"})
	op, err = c.CreateCheckpoint(ctx, "box", api.CheckpointCreate{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err == nil || !strings.Contains(err.Error(), "no space") {
		t.Errorf("a failed checkpoint: %v", err)
	}
	if n := len(srv.CheckpointList("box")); n != 1 {
		t.Errorf("%d checkpoints", n)
	}
}

func TestForkSandbox(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workspace: ptr("/w"), Mode: api.Direct,
		Labels: &map[string]string{"team": "x", "io.sandpit.env.key": "web"}, Ports: &[]api.Port{{HostPort: 1}}})
	srv.SetCheckpoints("box", api.Checkpoint{Name: ptr("good"), Disk: &api.CheckpointDisk{}}, api.Checkpoint{Name: ptr("files")})
	fork := func(req api.SandboxFork) *api.Sandbox {
		t.Helper()
		op, err := c.ForkSandbox(ctx, "box", req)
		if err != nil {
			t.Fatal(err)
		}
		if op, err = c.Wait(ctx, op.Id); err != nil {
			t.Fatal(err)
		}
		return op.Sandbox
	}
	sb := fork(api.SandboxFork{})
	if sb.Name != "box-fork" || sb.State != api.SandboxStateStopped || sb.ForkedFrom == nil || sb.ForkedFrom.Name != "box" || sb.ForkedFrom.Checkpoint != nil ||
		sb.Ports != nil || len(*sb.Labels) != 1 || !slices.ContainsFunc(*sb.Warnings, func(w string) bool { return strings.Contains(w, "same folder") }) {
		t.Errorf("fork = %+v", sb)
	}
	if sb = fork(api.SandboxFork{}); sb.Name == "box-fork" || !strings.HasPrefix(sb.Name, "box-fork-") {
		t.Errorf("second name = %s", sb.Name)
	}
	sb = fork(api.SandboxFork{Name: ptr("two"), Checkpoint: ptr("good"), Worktree: ptr("try/a"), Start: ptr(true)})
	if *sb.Workspace != "/w.worktrees/try/a" || sb.State != api.SandboxStateRunning || sb.ForkedFrom.Checkpoint == nil || len(*sb.Warnings) != 0 {
		t.Errorf("fork = %+v", sb)
	}
	for _, req := range []api.SandboxFork{{Name: ptr("two")}, {Checkpoint: ptr("none")}, {Checkpoint: ptr("files")}} {
		if _, err := c.ForkSandbox(ctx, "box", req); err == nil {
			t.Errorf("%+v gives no error", req)
		}
	}
	// A cancelled fork makes no sandbox.
	srv.Lock()
	srv.OpPolls = 100
	n := len(srv.Sandboxes)
	srv.Unlock()
	op, err := c.ForkSandbox(ctx, "box", api.SandboxFork{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelOperation(ctx, op.Id); err != nil {
		t.Error(err)
	}
	if _, err := c.Wait(ctx, op.Id); !client.IsConflict(err) {
		t.Errorf("cancelled fork: %v", err)
	}
	srv.Lock()
	defer srv.Unlock()
	if len(srv.Sandboxes) != n {
		t.Error("a cancelled fork made a sandbox")
	}
}
