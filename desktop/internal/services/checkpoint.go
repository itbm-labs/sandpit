package services

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The checkpoints and the forks of a sandbox. A checkpoint is its ID, its
// name, or "latest". The names, the paths and the patches come from the
// sandbox or from its workspace: show them only as text.

// Checkpoints returns the checkpoints of a sandbox, the oldest first.
func (s *SandboxService) Checkpoints(ctx context.Context, id string) ([]api.Checkpoint, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	list, err := s.d.Client.ListCheckpoints(ctx, id)
	if err != nil {
		return nil, checkpointsError(err)
	}
	return list, nil
}

// CreateCheckpoint makes a checkpoint of a sandbox. It returns the
// operation; give its ID to Wait.
func (s *SandboxService) CreateCheckpoint(ctx context.Context, id string, req api.CheckpointCreate) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.CreateCheckpoint(ctx, id, req)
}

// RestoreCheckpoint puts a sandbox back to a checkpoint. It returns the
// operation; give its ID to Wait. The daemon first keeps the state of now in
// a new checkpoint.
func (s *SandboxService) RestoreCheckpoint(ctx context.Context, id, checkpoint string, req api.CheckpointRestore) (*api.Operation, error) {
	if err := checkCheckpoint(id, checkpoint); err != nil {
		return nil, err
	}
	return s.d.Client.RestoreCheckpoint(ctx, id, checkpoint, req)
}

// RemoveCheckpoint removes a checkpoint and returns it.
func (s *SandboxService) RemoveCheckpoint(ctx context.Context, id, checkpoint string) (*api.Checkpoint, error) {
	if err := checkCheckpoint(id, checkpoint); err != nil {
		return nil, err
	}
	return s.d.Client.RemoveCheckpoint(ctx, id, checkpoint)
}

// DiffCheckpoint returns the changes from a checkpoint to another one. An
// empty to selects the state of now. With patch, the answer also has the
// patch of the workspace.
func (s *SandboxService) DiffCheckpoint(ctx context.Context, id, checkpoint, to string, patch bool) (*api.CheckpointDiff, error) {
	if err := checkCheckpoint(id, checkpoint); err != nil {
		return nil, err
	}
	params := &api.DiffCheckpointParams{}
	if to != "" {
		if err := checkID("checkpoint", to); err != nil {
			return nil, err
		}
		params.To = &to
	}
	if patch {
		params.Patch = &patch
	}
	return s.d.Client.DiffCheckpoint(ctx, id, checkpoint, params)
}

// Fork makes a new sandbox from the state of a sandbox or of one of its
// checkpoints. It returns the operation; give its ID to Wait. The path of the
// new workspace can start with "~", for the home folder.
func (s *SandboxService) Fork(ctx context.Context, id string, req api.SandboxFork) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	if p := str(req.Workspace); p != "" {
		abs, err := s.d.hostPath("new folder", p)
		if err != nil {
			return nil, err
		}
		req.Workspace = &abs
	}
	return s.d.Client.ForkSandbox(ctx, id, req)
}

// CancelCheckpoint cancels the operation op of CreateCheckpoint,
// RestoreCheckpoint or Fork. Wait then fails with the code conflict, and the
// sandbox is as before.
func (s *SandboxService) CancelCheckpoint(ctx context.Context, op string) error {
	if err := checkID("operation", op); err != nil {
		return err
	}
	_, err := s.d.Client.CancelOperation(ctx, op)
	return err
}

// checkpointsError explains the error of a daemon that has no checkpoints.
func checkpointsError(err error) error {
	if client.IsUnknownCall(err) {
		return &Error{Code: client.CodeNotImplemented, Message: "this version of the daemon has no checkpoints", Hint: "Update the daemon, and start it again."}
	}
	return err
}

func checkCheckpoint(id, checkpoint string) error {
	if err := checkID("sandbox", id); err != nil {
		return err
	}
	return checkID("checkpoint", checkpoint)
}
