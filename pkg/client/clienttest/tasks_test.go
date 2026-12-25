package clienttest

import (
	"context"
	"io"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestTasks(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	n := 2
	task, err := c.CreateTask(ctx, api.TaskCreate{Prompt: "x", Name: ptr("fix"), Count: &n, Agents: &[]string{"claude", "codex"}, Sandbox: api.SandboxCreate{Agent: "claude", Workspace: ptr("/w")}})
	if err != nil || len(task.Attempts) != 4 || task.Attempts[3].Sandbox != "fix-4" {
		t.Fatalf("task %+v: %v", task, err)
	}
	srv.SetTaskText(1, "log", "0123")
	srv.SetTaskText(1, "check", "ok")
	srv.SetTaskText(1, "diff:2", "delta")
	read := func(rc io.ReadCloser, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return string(b)
	}
	if got := read(c.TaskLog(ctx, "fix", 1, false, 2)); got != "23" {
		t.Errorf("log %q", got)
	}
	if got := read(c.TaskLog(ctx, "fix", 1, true, 0)) + read(c.TaskDiff(ctx, task.Id, 1, 2)); got != "okdelta" {
		t.Errorf("check and diff %q", got)
	}
	if _, err := c.TaskLog(ctx, "fix", 9, false, 0); err == nil {
		t.Error("an attempt that does not exist has a log")
	}
	if b, err := c.PickTaskAttempt(ctx, "fix", 2, ""); err != nil || b.Branch != "sandpit/fix-2" {
		t.Errorf("pick %+v: %v", b, err)
	}
	if err := c.RemoveTask(ctx, "fix", false); err == nil {
		t.Error("the remove of an active task passed")
	}
	if got, err := c.StopTask(ctx, "fix", 0); err != nil || got.Active || got.Attempts[0].State != api.TaskStateStopped {
		t.Errorf("stop %+v: %v", got, err)
	}
	if err := c.RemoveTask(ctx, "fix", false); err != nil {
		t.Error(err)
	}
	if list, err := c.ListTasks(ctx); err != nil || len(list) != 0 {
		t.Errorf("list %+v: %v", list, err)
	}

	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workspace: ptr("/w"), Mode: api.Clone})
	srv.SetBranch(api.SandboxBranch{Created: true, Work: api.SandboxWork{Base: "a", Commit: "b"}}, nil)
	op, err := c.CreateBranch(ctx, "box", api.SandboxBranchCreate{})
	if err != nil {
		t.Fatal(err)
	}
	if op, err = c.Wait(ctx, op.Id); err != nil || op.Branch == nil || op.Branch.Branch != "sandpit/box" {
		t.Errorf("branch %+v: %v", op, err)
	}
}
