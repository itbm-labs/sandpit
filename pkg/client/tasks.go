package client

import (
	"context"
	"io"
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of tasks, and the call that makes a branch from the
// work of a sandbox. A task runs one prompt in more than one sandbox. In each
// call, task is the ID or the name of a task, and attempt is the number of
// an attempt, from 1.

// CreateBranch starts the operation that makes a branch of the host
// repository from the work of a sandbox (the kind sandbox.branch). Use Wait
// to wait for the end: the field Branch of the operation is then the result.
// CancelOperation cancels it.
func (c *Client) CreateBranch(ctx context.Context, sandbox string, req api.SandboxBranchCreate) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.CreateSandboxBranchWithResponse(ctx, sandbox, &api.CreateSandboxBranchParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
	})
}

// ListTasks lists the tasks, the newest first.
func (c *Client) ListTasks(ctx context.Context) ([]api.Task, error) {
	resp, err := c.api.ListTasksWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// GetTask gets one task.
func (c *Client) GetTask(ctx context.Context, task string) (*api.Task, error) {
	resp, err := c.api.GetTaskWithResponse(ctx, task)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// CreateTask makes a task. The answer comes at once, and the attempts run in
// the background.
func (c *Client) CreateTask(ctx context.Context, req api.TaskCreate) (*api.Task, error) {
	return withRetry(ctx, func(key string) (*api.Task, error) {
		resp, err := c.api.CreateTaskWithResponse(ctx, &api.CreateTaskParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON201, resp.HTTPResponse, resp.Body)
	})
}

// StopTask stops an attempt of a task, or all attempts that did not end when
// attempt is 0. It waits for their end.
func (c *Client) StopTask(ctx context.Context, task string, attempt int) (*api.Task, error) {
	return withRetry(ctx, func(key string) (*api.Task, error) {
		params := &api.StopTaskParams{IdempotencyKey: &key}
		if attempt != 0 {
			params.Attempt = &attempt
		}
		resp, err := c.api.StopTaskWithResponse(ctx, task, params)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// RemoveTask removes a task, its results and its sandboxes. force first stops
// the attempts that did not end.
func (c *Client) RemoveTask(ctx context.Context, task string, force bool) error {
	params := &api.DeleteTaskParams{}
	if force {
		params.Force = &force
	}
	resp, err := c.api.DeleteTaskWithResponse(ctx, task, params)
	if err != nil {
		return c.transportErr(err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return responseError(resp.HTTPResponse, resp.Body)
	}
	return nil
}

// PickTaskAttempt makes a branch of the host repository from the result of an
// attempt. An empty branch means "sandpit/<sandbox name>".
func (c *Client) PickTaskAttempt(ctx context.Context, task string, attempt int, branch string) (*api.SandboxBranch, error) {
	return withRetry(ctx, func(key string) (*api.SandboxBranch, error) {
		body := api.TaskPick{}
		if branch != "" {
			body.Branch = &branch
		}
		resp, err := c.api.PickTaskAttemptWithResponse(ctx, task, attempt, &api.PickTaskAttemptParams{IdempotencyKey: &key}, body)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// TaskLog returns the log of an attempt from the byte offset to its end now,
// or with check the log of its check command. The text comes from the
// sandbox, so it is untrusted. The caller closes it.
func (c *Client) TaskLog(ctx context.Context, task string, attempt int, check bool, offset int64) (io.ReadCloser, error) {
	params := &api.GetTaskLogParams{}
	if check {
		params.Check = &check
	}
	if offset != 0 {
		params.Offset = &offset
	}
	resp, err := c.api.GetTaskLog(ctx, task, attempt, params)
	return c.textBody(resp, err)
}

// TaskDiff returns the changes of an attempt as a patch, or, when to is not
// 0, the changes from the result of attempt to the result of the attempt to.
// The text comes from the sandbox, so it is untrusted. The caller closes it.
func (c *Client) TaskDiff(ctx context.Context, task string, attempt, to int) (io.ReadCloser, error) {
	params := &api.GetTaskDiffParams{}
	if to != 0 {
		params.To = &to
	}
	resp, err := c.api.GetTaskDiff(ctx, task, attempt, params)
	return c.textBody(resp, err)
}

func (c *Client) textBody(resp *http.Response, err error) (io.ReadCloser, error) {
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}
