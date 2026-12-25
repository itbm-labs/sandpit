package services

import (
	"context"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestSandboxCheckpoints(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.set.Sandbox
	e.srv.AddSandbox(api.Sandbox{Name: "demo", Agent: "claude", Mode: api.Direct, Workspace: ptr("/w")})
	wait := func(op *api.Operation, err error) *api.Operation {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if op, err = s.Wait(ctx, op.Id); err != nil {
			t.Fatal(err)
		}
		return op
	}
	op := wait(s.CreateCheckpoint(ctx, "demo", api.CheckpointCreate{Name: ptr("good")}))
	if op.Checkpoint == nil || op.Checkpoint.Name == nil || *op.Checkpoint.Name != "good" {
		t.Fatalf("CreateCheckpoint = %+v", op)
	}
	if op = wait(s.RestoreCheckpoint(ctx, "demo", "good", api.CheckpointRestore{})); op.Checkpoint == nil || op.Checkpoint.Reason != api.CheckpointReasonRestore {
		t.Errorf("RestoreCheckpoint = %+v", op)
	}
	list, err := s.Checkpoints(ctx, "demo")
	if err != nil || len(list) != 2 {
		t.Fatalf("Checkpoints = %+v, %v", list, err)
	}

	e.srv.SetCheckpointDiff(api.CheckpointDiff{Workspace: &api.CheckpointChanges{Changes: []api.CheckpointChange{{Path: "a", Kind: api.CheckpointChangeKindAdded}}}, Patch: ptr("diff")})
	d, err := s.DiffCheckpoint(ctx, "demo", "good", "", false)
	if err != nil || d.To != "current" || d.Patch != nil || len(d.Workspace.Changes) != 1 {
		t.Errorf("DiffCheckpoint = %+v, %v", d, err)
	}
	d, err = s.DiffCheckpoint(ctx, "demo", "good", "latest", true)
	if err != nil || d.To != list[1].Id || d.Patch == nil || *d.Patch != "diff" {
		t.Errorf("DiffCheckpoint with to and patch = %+v, %v", d, err)
	}

	if op = wait(s.Fork(ctx, "demo", api.SandboxFork{Name: ptr("other"), Checkpoint: ptr("good")})); op.Sandbox == nil || op.Sandbox.Name != "other" {
		t.Errorf("Fork = %+v", op)
	}
	cp, err := s.RemoveCheckpoint(ctx, "demo", "good")
	if err != nil || cp.Id != list[0].Id {
		t.Errorf("RemoveCheckpoint = %+v, %v", cp, err)
	}
	if _, err := s.RemoveCheckpoint(ctx, "demo", "good"); errCode(err) != CodeNotFound {
		t.Errorf("a second RemoveCheckpoint = %v", err)
	}

	// Bad IDs do not go to the daemon.
	for name, call := range map[string]func() error{
		"list":    func() error { _, err := s.Checkpoints(ctx, ""); return err },
		"create":  func() error { _, err := s.CreateCheckpoint(ctx, "a\nb", api.CheckpointCreate{}); return err },
		"restore": func() error { _, err := s.RestoreCheckpoint(ctx, "demo", "", api.CheckpointRestore{}); return err },
		"remove":  func() error { _, err := s.RemoveCheckpoint(ctx, "", "good"); return err },
		"diff":    func() error { _, err := s.DiffCheckpoint(ctx, "demo", "good", "a\x1b", false); return err },
		"fork":    func() error { _, err := s.Fork(ctx, "", api.SandboxFork{}); return err },
	} {
		if err := call(); errCode(err) != CodeInvalid {
			t.Errorf("%s with a bad ID = %v", name, err)
		}
	}
}
