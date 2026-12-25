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
	h.mustRun(125, "history", "export", histOne, "-o", file)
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
	h.mustRun(125, "history", "prune", "--older-than", "2d", "--no-input")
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

// TestRunContinueFromHistory: a new sandbox gets the last conversation that
// can go on from the history, before the agent starts.
func TestRunContinueFromHistory(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.addHistory(ws)
	h.mustRun(0, "run", "claude", ws, "-d", "--continue", "--", "--verbose")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.AgentArgs != nil || req.StartAgent == nil || *req.StartAgent {
		t.Errorf("the sandbox keeps the arguments %v, or it starts the agent too early", req.AgentArgs)
	}
	if len(h.srv.Restored(histTwo)) != 1 || len(h.srv.Restored(histOne)) != 0 {
		t.Errorf("restored: %v, %v", h.srv.Restored(histOne), h.srv.Restored(histTwo))
	}
	x := h.srv.Execs[h.srv.Restored(histTwo)[0]+".agent"]
	if x == nil || !slices.Equal(x.Cmd, []string{"claude", "--continue", "--verbose"}) || x.Resumed == nil || !*x.Resumed {
		t.Errorf("the agent session = %+v", x)
	}
	if !strings.Contains(h.errs(), `Continuing the conversation "add a test" of sandbox gone (2 days ago).`) || strings.Contains(h.errs(), "a new one") {
		t.Errorf("stderr %q", h.errs())
	}
	// The sandbox exists now, and has its own conversation.
	h.mustRun(0, "stop", "claude-app")
	h.srv.Lock()
	x.Running = false
	h.srv.Unlock()
	h.mustRun(0, "run", "claude", ws, "-d", "--continue")
	if strings.Contains(h.errs(), "Continuing the conversation") || strings.Contains(h.errs(), "a new one") || len(h.srv.Restored(histTwo)) != 1 {
		t.Errorf("stderr %q", h.errs())
	}
}

// TestRunContinuePromptFromHistory: a run with a task also goes on with the
// conversation of an earlier task, which the agent does not open in a
// terminal.
func TestRunContinuePromptFromHistory(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.srv.AddHistory(api.HistoryEntry{
		Id: histOne, Agent: "claude", Session: "s1", Workspace: &ws, SandboxId: "sb-gone", Sandbox: "gone",
		Title: ptr("fix it"), CanContinuePrompt: ptr(true),
	}, "")
	h.mustRun(0, "history", "ls")
	if !strings.Contains(h.out(), "with --prompt") {
		t.Errorf("history ls: %q", h.out())
	}
	h.mustRun(0, "run", "claude", ws, "--name", "one", "--prompt", "go on", "--continue")
	if n := len(h.srv.Restored(histOne)); n != 1 || !strings.Contains(h.errs(), `Continuing the conversation "fix it" of sandbox gone`) {
		t.Errorf("%d restores, stderr %q", n, h.errs())
	}
	h.mustRun(0, "run", "claude", ws, "--name", "two", "-d", "--continue")
	if n := len(h.srv.Restored(histOne)); n != 1 || !strings.Contains(h.errs(), "so it starts a new one") {
		t.Errorf("in a terminal: %d restores, stderr %q", n, h.errs())
	}
}

func TestRunContinueWithNoHistory(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.addHistory("/another/folder")
	h.mustRun(0, "run", "claude", ws, "-d", "--continue")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.AgentArgs != nil || !strings.Contains(h.errs(), "The agent claude has no earlier conversation in sandbox claude-app, so it starts a new one.") {
		t.Errorf("agent arguments %v, stderr %q", req.AgentArgs, h.errs())
	}
	// A sandbox with no folder has no history of a folder.
	h.mustRun(0, "run", "claude", "-d", "--continue", "--mode", "mountless", "--name", "x1")
	if !strings.Contains(h.errs(), "so it starts a new one") {
		t.Errorf("mountless: stderr %q", h.errs())
	}
	if n := len(h.srv.Restored(histOne)) + len(h.srv.Restored(histTwo)); n != 0 {
		t.Errorf("%d restores", n)
	}
	h.mustRun(125, "run", "shell", ws, "-d", "--continue")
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
	h.srv.AddSandbox(api.Sandbox{Id: "id-three", Name: "three", Agent: "claude", State: api.SandboxStateStopped})
	h.srv.AddHistory(api.HistoryEntry{Id: "three111", Agent: "claude", SandboxId: "id-three", Sandbox: "three"}, "")
	h.mustRun(0, "prune", "-f")
	if !strings.Contains(h.errs(), "1 conversation of three stays in the history") {
		t.Errorf("prune: stderr %q", h.errs())
	}
	h.srv.AddSandbox(api.Sandbox{Name: "four", Agent: "claude"})
	h.mustRun(0, "reset", "-f")
	if !strings.Contains(h.errs(), "2 conversations stay in the history. To remove them, run: sandpit history prune --all") || len(h.srv.HistoryIDs()) != 2 {
		t.Errorf("reset: stderr %q, history %v", h.errs(), h.srv.HistoryIDs())
	}
}

func TestResetOneConversation(t *testing.T) {
	h := newHarness(t)
	h.srv.AddHistory(api.HistoryEntry{Id: histOne, Agent: "claude"}, "")
	h.mustRun(0, "reset", "-f")
	if !strings.Contains(h.errs(), "1 conversation stays in the history. To remove it, run: sandpit history prune --all") {
		t.Errorf("stderr %q", h.errs())
	}
}

// TestRmAsksForLostConversations: rm, prune and stop tell the user that the
// history can miss conversations.
func TestRmAsksForLostConversations(t *testing.T) {
	const gap = "The history does not have all conversations of the agent: the copy took too long."
	h := newHarness(t)
	add := func(name string, state api.SandboxState, gap *string) {
		h.srv.AddSandbox(api.Sandbox{Name: name, Agent: "claude", State: state, HistoryGap: gap})
	}
	add("a", api.SandboxStateStopped, ptr(gap))
	add("b", api.SandboxStateStopped, nil)
	add("c", api.SandboxStateRunning, ptr(gap))
	h.mustRun(125, "rm", "a")
	if !strings.Contains(h.errs(), gap) || !strings.Contains(h.errs(), "Hint: Run: sandpit rm -f a (to copy the conversations first, start the sandbox and stop it again)") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "stop", "c")
	if !strings.Contains(h.errs(), "Warning: "+gap) {
		t.Errorf("stop: stderr = %q", h.errs())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "rm", "a")
	if !strings.Contains(h.errs(), gap+" Remove it and lose them? [y/N]") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "prune")
	if !strings.Contains(h.errs(), "The history can miss conversations of a, c. Remove 3 stopped sandboxes and their disks (a, b, c)? [y/N]") {
		t.Errorf("prune: stderr = %q", h.errs())
	}
	if n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/a")); n != 0 {
		t.Fatal("the sandbox was removed with no answer")
	}
	h.stdin = strings.NewReader("")
	h.mustRun(0, "rm", "a", "--forget-history")
	h.mustRun(0, "rm", "-f", "c")
}
