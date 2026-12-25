//go:build e2e

package e2e

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestMemoryLimitTellsTheReason checks that a gVisor sandbox that needs more
// than its memory limit stops, and that exec, ls, inspect and the next
// start tell the reason.
func TestMemoryLimitTellsTheReason(t *testing.T) {
	requireBackend(t, backendGVisor)
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t), "--memory", "256MiB")
	if slices.Contains(strList(d.Inspect(t, sb.Name).Limited), "resource-limits") {
		t.Skip("this host cannot apply the memory limit")
	}
	r := d.Exec(t, sb.Name, "sh", "-c", "dd if=/dev/zero of=/dev/shm/fill bs=1M count=1024; echo end")
	if r.Code != 125 || !strings.Contains(r.Stderr, "stopped before the command exited") ||
		!strings.Contains(r.Stderr, "more than its memory limit of 256 MiB") || strings.Contains(r.Stdout, "end") {
		t.Fatalf("exec above the memory limit: %s", r)
	}
	got := d.Inspect(t, sb.Name)
	if got.State != api.SandboxStateStopped || got.StopReason == nil || *got.StopReason != "memory-limit" {
		t.Errorf("state %s, stop reason %v", got.State, got.StopReason)
	}
	if ls := d.MustRun(t, "ls", "--all"); !strings.Contains(ls.Stdout, "stopped (memory limit)") {
		t.Errorf("ls does not have the reason: %s", ls)
	}

	// The next exec starts the sandbox again, and the notices go to stderr.
	r = d.Exec(t, sb.Name, "echo", "again")
	if r.Code != 0 || r.Stdout != "again\n" || !strings.Contains(r.Stderr, "needed more than its memory limit") {
		t.Errorf("exec after the stop: %s", r)
	}
	if got := d.Inspect(t, sb.Name); got.State != api.SandboxStateRunning || got.StopReason != nil {
		t.Errorf("after the start: state %s, stop reason %v", got.State, got.StopReason)
	}
	d.MustRun(t, "stop", sb.Name)
	if r := d.Run(t, "exec", "--no-start", sb.Name, "--", "true"); r.Code != 125 || !strings.Contains(r.Stderr, "is not running") {
		t.Errorf("exec --no-start of a stopped sandbox: %s", r)
	}
}
