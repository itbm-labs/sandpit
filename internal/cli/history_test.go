package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

const (
	histOne = "111111111111"
	histTwo = "222222222222"
)

// addHistory gives the fake daemon two conversations of the removed sandbox
// "gone" for the workspace ws. The second one is not the last one, but only
// it can go on.
func (h *harness) addHistory(ws string) {
	e := api.HistoryEntry{
		Id: histOne, Agent: "claude", Session: "s1", Workspace: &ws, SandboxId: "sb-gone", Sandbox: "gone",
		Title: ptr("fix\x1b[2J it"), SizeBytes: 2048, Transcript: true,
	}
	h.srv.AddHistory(e, "# fix\n\ntext \x1b[2J\n")
	e.Id, e.Session, e.Title, e.CanContinue = histTwo, "s2", ptr("add a test"), true
	e.UpdatedAt = time.Now().Add(-50 * time.Hour)
	h.srv.AddHistory(e, "# add a test\n")
}

func TestHistoryLs(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "history", "ls")
	if !strings.Contains(h.errs(), "No conversations.") {
		t.Errorf("stderr %q", h.errs())
	}
	h.addHistory("/src/app")
	h.mustRun(0, "history", "ls")
	for _, want := range []string{histOne, `fix\x1b[2J it`, "add a test", "2.0 KiB", "yes", "/src/app", "gone"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("no %q in %q", want, h.out())
		}
	}
	h.mustRun(0, "history", "ls", "-q", "--agent", "codex")
	if h.out() != "" {
		t.Errorf("conversations of codex: %q", h.out())
	}
}

func TestHistoryShowAndExport(t *testing.T) {
	h := newHarness(t)
	h.addHistory("/src/app")
	h.mustRun(0, "history", "show", "1111")
	if h.out() != "# fix\n\ntext \x1b[2J\n" {
		t.Errorf("show in a pipe = %q", h.out())
	}
	h.term.isTerm = true
	h.mustRun(0, "history", "show", histOne)
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("show on a terminal = %q", h.out())
	}
	h.mustRun(125, "history", "export", histOne, "--files")
	file := filepath.Join(t.TempDir(), "c.tar")
	h.mustRun(0, "history", "export", histOne, "--files", "-o", file)
	fi, err := os.Stat(file)
	if err != nil || fi.Size() == 0 || hostOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("the file = %v, %v", fi, err)
	}
	h.mustRun(1, "history", "export", histOne, "-o", file)
	if !strings.Contains(h.errs(), "exists") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(125, "history", "show", "9999")
}

func TestHistoryPrune(t *testing.T) {
	h := newHarness(t)
	h.addHistory("/src/app")
	h.mustRun(125, "history", "prune")
	h.mustRun(125, "history", "prune", "--older-than", "soon")
	h.mustRun(0, "history", "prune", "--older-than", "2d", "--dry-run")
	if h.out() != histTwo+"\n" || len(h.srv.HistoryIDs()) != 2 {
		t.Errorf("dry run: %q, %v", h.out(), h.srv.HistoryIDs())
	}
	h.mustRun(1, "history", "prune", "--older-than", "2d", "--no-input")
	h.mustRun(0, "history", "prune", "--older-than", "2d", "-f")
	if ids := h.srv.HistoryIDs(); !slices.Equal(ids, []string{histOne}) {
		t.Errorf("after prune: %v", ids)
	}
	h.mustRun(0, "history", "rm", histOne)
	if ids := h.srv.HistoryIDs(); len(ids) != 0 {
		t.Errorf("after rm: %v", ids)
	}
}

func TestHistoryRestore(t *testing.T) {
	h := newHarness(t)
	h.addHistory("/src/app")
	sb := h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped})
	h.mustRun(0, "history", "restore", histOne, "box")
	if got := h.srv.Restored(histOne); !slices.Equal(got, []string{sb.Id}) {
		t.Errorf("restored to %v", got)
	}
	h.mustRun(125, "history", "restore", histOne, "box")
}

func TestRunContinue(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.addHistory(ws)
	h.mustRun(0, "run", "claude", ws, "-d", "--continue", "--", "--verbose")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.AgentArgs == nil || !slices.Equal(*req.AgentArgs, []string{"--continue", "--verbose"}) {
		t.Errorf("agent arguments %v", req.AgentArgs)
	}
	if len(h.srv.Restored(histTwo)) != 1 || len(h.srv.Restored(histOne)) != 0 {
		t.Errorf("restored: %v, %v", h.srv.Restored(histOne), h.srv.Restored(histTwo))
	}
	if !strings.Contains(h.errs(), `"add a test"`) {
		t.Errorf("stderr %q", h.errs())
	}
	// The sandbox exists now.
	h.mustRun(0, "run", "claude", ws, "-d", "--continue")
	if !strings.Contains(h.errs(), "has its own conversations") || len(h.srv.Restored(histTwo)) != 1 {
		t.Errorf("stderr %q", h.errs())
	}
}

func TestRunContinueWithNoHistory(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.mustRun(0, "run", "claude", ws, "-d", "--continue")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.AgentArgs != nil && len(*req.AgentArgs) > 0 || !strings.Contains(h.errs(), "The agent starts a new one") {
		t.Errorf("agent arguments %v, stderr %q", req.AgentArgs, h.errs())
	}
	h.mustRun(1, "run", "claude", "-d", "--continue", "--mode", "mountless", "--name", "x")
	h.mustRun(1, "run", "shell", ws, "-d", "--continue")
}

func TestRemoveAndHistory(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"one", "two"} {
		sb := h.srv.AddSandbox(api.Sandbox{Name: name, Agent: "claude", State: api.SandboxStateStopped})
		h.srv.AddHistory(api.HistoryEntry{Id: name + "11111", Agent: "claude", SandboxId: sb.Id, Sandbox: name}, "")
	}
	h.mustRun(0, "rm", "one")
	if !strings.Contains(h.errs(), "1 conversation of one stays in the history") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "rm", "two", "--forget-history")
	if ids := h.srv.HistoryIDs(); !slices.Equal(ids, []string{"one11111"}) {
		t.Errorf("history = %v", ids)
	}
}
