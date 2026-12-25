package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// openCheckpoints starts the dashboard with the Checkpoints part of
// claude-app, with the checkpoints list.
func openCheckpoints(t *testing.T, sb api.Sandbox, list ...api.Checkpoint) *harness {
	t.Helper()
	h := newHarness(t)
	h.srv.AddSandbox(sb)
	h.srv.SetCheckpoints(sb.Name, list...)
	h.start(func(o *Options) { o.Sandbox = sb.Name })
	h.waitReady()
	h.waitText("[Info]")
	h.press("left", "left", "left")
	h.waitText("[Checkpoints]")
	h.waitFor("the list of the checkpoints", func(m *model) bool { p := detailOf(m).cps; return p.loaded && !p.loading })
	return h
}

func twoCheckpoints() []api.Checkpoint {
	return []api.Checkpoint{
		{Id: "cp-aaaa0001", Name: ptr("before\x1b[2J"), CreatedAt: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC),
			Disk: &api.CheckpointDisk{Bytes: 5 << 20}, Workspace: &api.CheckpointWorkspace{Path: "/home/me/src/app", Files: 12}},
		{Id: "cp-aaaa0002", Reason: api.CheckpointReasonApply, CreatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			Workspace: &api.CheckpointWorkspace{Path: "/home/me/src/app", Files: 1}},
	}
}

func directSandbox() api.Sandbox {
	sb := sandbox("claude-app", "claude", api.SandboxStateRunning, "/home/me/src/app")
	sb.Mode = api.Direct
	return sb
}

// TestCheckpoints checks the list, and each action on a checkpoint.
func TestCheckpoints(t *testing.T) {
	h := openCheckpoints(t, directSandbox(), twoCheckpoints()...)
	h.waitText("2 checkpoints, 5.0 MiB.")
	h.goldenSub("list")

	// The newest one is selected. It has no disk, so it cannot make a fork.
	h.press("f")
	h.waitText("The checkpoint has no disk, so it cannot make a fork.")

	h.press("down", "enter")
	h.waitText("Restore claude-app to the checkpoint before")
	h.goldenSub("restore")
	// Another key and n do nothing.
	h.press("enter", "n")
	h.waitText("[Checkpoints]")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/checkpoints/cp-aaaa0001/restore")); n != 0 {
		t.Fatalf("%d restores with no yes", n)
	}
	h.press("enter", "y")
	h.waitText("claude-app is back to the checkpoint before")
	h.waitFor("the state from before", func(m *model) bool { return len(detailOf(m).cps.list) == 3 })

	// The selection stays on the same checkpoint after a new one.
	h.press("f")
	h.waitText("Make a fork of claude-app from the checkpoint before")
	h.waitText("The fork uses the same workspace folder as claude-app.")
	h.waitText("--checkpoint before")
	h.press("y")
	h.waitText("Made the sandbox claude-app-fork.")

	h.press("x")
	h.waitText("Remove the checkpoint before")
	h.press("y")
	h.waitText("Removed the checkpoint before")
	h.waitFor("the end of the list", func(m *model) bool { return len(detailOf(m).cps.list) == 2 })

	h.press("n")
	h.waitText("Made the checkpoint cp-")
	h.waitFor("the new checkpoint", func(m *model) bool { return len(detailOf(m).cps.list) == 3 })
	if list := h.srv.CheckpointList("claude-app"); len(list) != 3 || list[0].Id != "cp-aaaa0002" {
		t.Errorf("checkpoints = %+v", list)
	}
	if strings.Contains(h.frame(), "\x1b[2J") {
		t.Error("the screen has a control sequence of a name")
	}

	// The Info part shows the number.
	h.press("right", "right", "right")
	h.waitText("[Info]")
	h.waitText("  Checkpoints 3")
}

// TestCheckpointsEmptyAndError checks a sandbox with no checkpoints, an
// action that fails, and the change of another client.
func TestCheckpointsEmptyAndError(t *testing.T) {
	h := openCheckpoints(t, directSandbox())
	h.waitText("No checkpoints. Press n to save the state of the sandbox.")
	h.press("enter")
	h.waitText("There is no checkpoint. Press n to make one.")
	h.srv.SetFailCheckpoint(&api.Error{Code: "unavailable", Message: "the disk is full\x1b[2J"})
	h.press("n")
	h.waitText("Cannot make a checkpoint of claude-app: the disk is full")

	h.srv.SetCheckpoints("claude-app", twoCheckpoints()...)
	h.press("r")
	h.waitText("2 checkpoints")
}

// TestCheckpointsOneAction checks that the part starts one action at a time.
func TestCheckpointsOneAction(t *testing.T) {
	h := openCheckpoints(t, directSandbox(), twoCheckpoints()...)
	h.srv.Lock()
	h.srv.OpPolls = 1 << 30
	h.srv.Unlock()
	h.press("n")
	h.waitText("Making a checkpoint of claude-app…")
	h.press("n")
	h.waitText("Another action on a checkpoint runs. Wait for its end.")
	h.srv.Lock()
	h.srv.OpPolls = 1
	h.srv.Unlock()
	h.waitText("Made the checkpoint cp-")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/checkpoints")); n != 1 {
		t.Errorf("%d requests", n)
	}
}

// TestRestorePrompt checks the text of the question for each kind of
// checkpoint: it tells which parts go back.
func TestRestorePrompt(t *testing.T) {
	disk, ws := &api.CheckpointDisk{}, &api.CheckpointWorkspace{}
	for _, tc := range []struct {
		name               string
		mode               api.WorkspaceMode
		state              api.SandboxState
		cp                 api.Checkpoint
		disk, files, stops bool
	}{
		{"direct", api.Direct, api.SandboxStateRunning, api.Checkpoint{Id: "cp-1", Disk: disk, Workspace: ws}, true, true, true},
		{"stopped", api.Direct, api.SandboxStateStopped, api.Checkpoint{Id: "cp-1", Disk: disk, Workspace: ws}, true, true, false},
		{"review", api.Review, api.SandboxStateRunning, api.Checkpoint{Id: "cp-1", Disk: disk, Workspace: ws}, true, false, true},
		{"before an apply", api.Review, api.SandboxStateRunning, api.Checkpoint{Id: "cp-1", Workspace: ws}, false, true, false},
		{"mountless", api.Mountless, api.SandboxStateStopped, api.Checkpoint{Id: "cp-1", Disk: disk}, true, false, false},
	} {
		e := newEnv(t.Context(), Options{Getenv: os.Getenv})
		sb := sandbox("box", "claude", tc.state, "/w")
		sb.Mode = tc.mode
		e.rows = []row{{sb: sb}}
		text := strings.Join(newCheckpointsPart(e, "box").restorePrompt(tc.cp).lines, "\n")
		for what, want := range map[string]bool{"The disk of the sandbox": tc.disk, "The files of the workspace on the host": tc.files, "Sandpit stops it": tc.stops, "first keeps the state": true} {
			if strings.Contains(text, what) != want {
				t.Errorf("%s: %q in the text is %v, want %v:\n%s", tc.name, what, !want, want, text)
			}
		}
	}
}
