package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of checkpoints and forks. A checkpoint is a copy
// of the state of a sandbox: its disk, and in direct and review mode also
// the files of the host workspace. It has no memory state. In each call,
// checkpoint is the ID or the name of a checkpoint, or CheckpointLatest.

// CheckpointLatest is the newest checkpoint of a sandbox, and
// CheckpointCurrent is the state of the sandbox now, for DiffCheckpoint.
const (
	CheckpointLatest  = "latest"
	CheckpointCurrent = "current"
)

// ListCheckpoints lists the checkpoints of a sandbox, the oldest first.
func (c *Client) ListCheckpoints(ctx context.Context, sandbox string) ([]api.Checkpoint, error) {
	resp, err := c.api.ListCheckpointsWithResponse(ctx, sandbox)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// GetCheckpoint gets one checkpoint of a sandbox.
func (c *Client) GetCheckpoint(ctx context.Context, sandbox, checkpoint string) (*api.Checkpoint, error) {
	resp, err := c.api.GetCheckpointWithResponse(ctx, sandbox, checkpoint)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// CreateCheckpoint starts the operation that makes a checkpoint of a
// sandbox (the kind checkpoint.create). A running sandbox runs on. Use Wait
// to wait for the end: the field Checkpoint of the operation is then the new
// checkpoint. CancelOperation cancels it.
func (c *Client) CreateCheckpoint(ctx context.Context, sandbox string, req api.CheckpointCreate) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.CreateCheckpointWithResponse(ctx, sandbox, &api.CreateCheckpointParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
	})
}

// RestoreCheckpoint starts the operation that puts the state of a
// checkpoint back (the kind checkpoint.restore). A restore of the disk
// stops a running sandbox, and starts it again. The daemon first makes a
// checkpoint of the state of now. Use Wait to wait for the end: the field
// Checkpoint of the operation is then that new checkpoint.
func (c *Client) RestoreCheckpoint(ctx context.Context, sandbox, checkpoint string, req api.CheckpointRestore) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.RestoreCheckpointWithResponse(ctx, sandbox, checkpoint, &api.RestoreCheckpointParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
	})
}

// RemoveCheckpoint removes a checkpoint of a sandbox, and returns it.
func (c *Client) RemoveCheckpoint(ctx context.Context, sandbox, checkpoint string) (*api.Checkpoint, error) {
	resp, err := c.api.DeleteCheckpointWithResponse(ctx, sandbox, checkpoint)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// DiffCheckpoint lists the files that changed between a checkpoint and
// another state of the sandbox: params.To, or the state of now. params can
// be nil. For the state of now of a running sandbox, the daemon copies a
// part of the disk first, so the call can take some time.
//
// The paths and the patch come from the sandbox, so they are untrusted
// data. Before you show them on a terminal, escape the control characters.
func (c *Client) DiffCheckpoint(ctx context.Context, sandbox, checkpoint string, params *api.DiffCheckpointParams) (*api.CheckpointDiff, error) {
	if params == nil {
		params = &api.DiffCheckpointParams{}
	}
	resp, err := c.api.DiffCheckpointWithResponse(ctx, sandbox, checkpoint, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// ForkSandbox starts the operation that makes a new sandbox from the state
// of a sandbox, or of one of its checkpoints (the kind sandbox.fork). The
// source does not change, and it can run on. Use Wait to wait for the new
// sandbox. CancelOperation cancels the operation.
func (c *Client) ForkSandbox(ctx context.Context, sandbox string, req api.SandboxFork) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.ForkSandboxWithResponse(ctx, sandbox, &api.ForkSandboxParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
	})
}
