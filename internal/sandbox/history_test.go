package sandbox

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/history"
)

const (
	historySession = "11111111-2222-4333-8444-555555555555"
	historyLine    = `{"type":"user","entrypoint":"cli","cwd":"CWD","timestamp":"2026-12-25T10:00:00Z","message":{"content":"fix the test"}}` + "\n"
)

// setFiles gives the fake guest its files.
func (g *fakeGuest) setFiles(files map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.files = files
}

func (g *fakeGuest) getFiles() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.files)
}

// historyBox makes a running sandbox. It returns the home folder of its
// agent and the text of a conversation in its folder.
func historyBox(te *testEnv, agent, ws, name string) (sb *Sandbox, home, body string) {
	te.t.Helper()
	sb = te.create(CreateRequest{Name: name, Agent: agent, Workspace: ws, Start: true})
	_, home, _, _ = te.mi.agentIdentity(sb)
	return sb, home, strings.ReplaceAll(historyLine, "CWD", sb.Workdir)
}

func claudeFileOf(home, workdir string) string {
	return home + "/.claude/projects/" + strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(workdir) + "/" + historySession + ".jsonl"
}

func TestHistoryAtStopAndRemove(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	ws := workspaceDir(t, "app")
	sb, home, body := historyBox(te, "claude", ws, "one")
	name := claudeFileOf(home, sb.Workdir)
	g := te.drv.guest(sb.ID)
	g.setFiles(map[string]string{name: body, home + "/.claude/.credentials.json": "secret"})

	te.mustOp(te.m.Stop(ctx, "one", defaultStopTimeout))
	list := te.m.History(history.Filter{Sandbox: "one"})
	if len(list) != 1 || list[0].Info.Title != "fix the test" || list[0].Workspace != sb.Workspace || !list[0].CanContinue() {
		t.Fatalf("history after a stop = %+v", list)
	}
	for _, r := range g.ops(guestproto.OpFilesGet) {
		if r.Path != home+"/.claude/projects" {
			t.Errorf("the daemon read %s", r.Path)
		}
	}
	// A stop with a timeout of 0 does not wait for the guest.
	te.mustOp(te.m.Start(ctx, "one"))
	n := len(g.ops(guestproto.OpFilesGet))
	te.mustOp(te.m.Stop(ctx, "one", 0))
	if len(g.ops(guestproto.OpFilesGet)) != n {
		t.Error("a stop with a timeout of 0 read the conversations")
	}
	te.mustOp(te.m.Start(ctx, "one"))
	g.setFiles(map[string]string{name: body + body})
	te.mustOp(te.m.Remove(ctx, "one", true))
	list = te.m.History(history.Filter{Agent: "claude", Workspace: sb.Workspace})
	if len(list) != 1 || list[0].Info.Messages != 2 {
		t.Fatalf("history after a forced remove = %+v", list)
	}
	link := filepath.Join(filepath.Dir(ws), "link")
	if err := os.Symlink(ws, link); err == nil {
		if n := len(te.m.History(history.Filter{Workspace: link})); n != 1 {
			t.Errorf("%d conversations for a link to the workspace", n)
		}
	}
	if n := len(te.m.History(history.Filter{Workspace: filepath.Dir(ws)})); n != 0 {
		t.Errorf("%d conversations for another folder", n)
	}
	id := list[0].ID
	write, err := te.m.HistoryTranscript(id)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := write(&b); err != nil || !strings.Contains(b.String(), "fix the test") {
		t.Errorf("transcript = %q, %v", b.String(), err)
	}

	// A new sandbox gets the conversation when the user asks for it.
	sb2, home, _ := historyBox(te, "claude", ws, "two")
	g2 := te.drv.guest(sb2.ID)
	g2.setFiles(map[string]string{home + "/x": ""})
	if err := te.m.RestoreHistory(ctx, id, "two"); err != nil {
		t.Fatal(err)
	}
	if got := g2.getFiles()[name]; got != body+body {
		t.Errorf("the conversation in the new sandbox = %q in %v", got, g2.getFiles())
	}
	wantCode(t, te.m.RestoreHistory(ctx, id, "two"), CodeConflict)
	wantCode(t, te.m.RestoreHistory(ctx, "ffffffffffff", "two"), CodeNotFound)
	historyBox(te, "codex", ws, "three")
	wantCode(t, te.m.RestoreHistory(ctx, id, "three"), CodeConflict)
	te.mustOp(te.m.Stop(ctx, "two", 0))
	wantCode(t, te.m.RestoreHistory(ctx, id, "two"), CodeConflict)

	// The history stays after a restart of the daemon.
	te.reopen()
	if n := len(te.m.History(history.Filter{})); n != 1 {
		t.Fatalf("%d conversations after a restart", n)
	}
	if err := te.m.RemoveHistory(id); err != nil {
		t.Fatal(err)
	}
	wantCode(t, te.m.RemoveHistory(id), CodeNotFound)
	if names, _ := filepath.Glob(filepath.Join(te.paths.HistoryDir(), "*")); len(names) != 0 {
		t.Errorf("files stay: %v", names)
	}
}

func TestHistoryOff(t *testing.T) {
	te := newTestEnv(t)
	te.setSettings(func(s *config.Settings) { s.History.Keep = new(bool) })
	sb, home, body := historyBox(te, "claude", workspaceDir(t, "app"), "one")
	g := te.drv.guest(sb.ID)
	g.setFiles(map[string]string{claudeFileOf(home, sb.Workdir): body})
	te.mustOp(te.m.Stop(context.Background(), "one", defaultStopTimeout))
	if n := len(te.m.History(history.Filter{})); n != 0 || len(g.ops(guestproto.OpFilesGet)) != 0 {
		t.Errorf("%d conversations with history.keep: false", n)
	}
}

func TestHistoryWarningOfARemove(t *testing.T) {
	te := newTestEnv(t)
	te.setSettings(func(s *config.Settings) { s.History.MaxSize = 16 << 20 })
	sb, home, body := historyBox(te, "claude", workspaceDir(t, "app"), "one")
	te.drv.guest(sb.ID).setFiles(map[string]string{claudeFileOf(home, sb.Workdir): strings.Repeat(body, (4<<20)/len(body)+1)})
	op := te.mustOp(te.m.Remove(context.Background(), "one", true))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 1 || !strings.Contains(op.Sandbox.Warnings[0], "does not have all conversations") {
		t.Errorf("the operation = %+v", op.Sandbox)
	}
}

// TestHistoryGap: a user must know before a remove that the history does not
// have all conversations of a stopped sandbox.
func TestHistoryGap(t *testing.T) {
	const (
		missing = "The history does not have all conversations of the agent: "
		unknown = "The history can miss the last conversations of the agent: "
	)
	te := newTestEnv(t)
	te.setSettings(func(s *config.Settings) { s.History.MaxSize = 16 << 20 })
	sb := te.create(CreateRequest{Name: "one", Agent: "claude", Workspace: workspaceDir(t, "app")})
	gap := func(step, want string) {
		t.Helper()
		got := te.get("one").HistoryGap
		if want == "" && got != "" || !strings.HasPrefix(got, want) {
			t.Errorf("%s: the gap is %q, want %q", step, got, want)
		}
		if list := te.m.List(bg, ListFilter{}); len(list) != 1 || list[0].HistoryGap != got {
			t.Errorf("%s: List gives another gap than %q", step, got)
		}
	}
	gap("a sandbox that did not start", "")
	te.mustOp(te.m.Start(bg, "one"))
	gap("a running sandbox", "")
	_, home, _, _ := te.mi.agentIdentity(te.get("one"))
	body := strings.ReplaceAll(historyLine, "CWD", sb.Workdir)
	name := claudeFileOf(home, sb.Workdir)
	te.drv.guest(sb.ID).setFiles(map[string]string{name: strings.Repeat(body, (4<<20)/len(body)+1)})
	op := te.mustOp(te.m.Stop(bg, "one", defaultStopTimeout))
	if op.Sandbox == nil || !strings.HasPrefix(op.Sandbox.HistoryGap, missing) || !strings.HasSuffix(op.Sandbox.HistoryGap, "its part of the history.") {
		t.Errorf("the stop operation = %+v", op.Sandbox)
	}
	gap("a conversation that is too large", missing)
	te.reopen()
	gap("a restart of the daemon", missing)
	te.setSettings(func(s *config.Settings) { s.History.Keep = new(bool) })
	gap("history.keep: false", "")
	te.setSettings(func(s *config.Settings) { s.History.Keep = nil })

	te.mustOp(te.m.Start(bg, "one"))
	te.drv.guest(sb.ID).setFiles(map[string]string{name: body})
	te.mustOp(te.m.Stop(bg, "one", defaultStopTimeout))
	gap("a good stop", "")
	te.mustOp(te.m.Start(bg, "one"))
	te.mustOp(te.m.Stop(bg, "one", 0))
	gap("a stop with a timeout of 0", unknown)
	te.mustOp(te.m.Start(bg, "one"))
	te.mustOp(te.m.Stop(bg, "one", defaultStopTimeout))
	te.mustOp(te.m.Start(bg, "one"))
	te.drv.crash(sb.ID)
	eventually(t, "the sandbox stopped", func() bool { return te.get("one").State == StateStopped })
	gap("a crash", unknown)

	// The state file of an earlier version has no history state.
	e, _ := te.mi.lookup("one")
	if xerr := recreateHistoryError(te.get("one"), te.mi.historyGap(te.get("one"))); xerr == nil || xerr.Code != CodeConflict {
		t.Errorf("a recreate that loses conversations = %v", xerr)
	}
	te.mi.update(e, func(s *Sandbox) { s.History = nil })
	op = te.mustOp(te.m.Remove(bg, "one", false))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 1 || !strings.HasPrefix(op.Sandbox.Warnings[0], unknown) {
		t.Errorf("the remove operation = %+v", op.Sandbox)
	}

	te.create(CreateRequest{Name: "one", Agent: "shell", Workspace: workspaceDir(t, "shell"), Start: true})
	te.mustOp(te.m.Stop(bg, "one", 0))
	gap("an agent with no history", "")
}

// TestHistoryNotAtTheDiskLimit: a sandbox above its disk limit must stop at
// once. A guest that sends the conversations slowly would get more time to
// write.
func TestHistoryNotAtTheDiskLimit(t *testing.T) {
	te := newTestEnv(t)
	sb, home, body := historyBox(te, "claude", workspaceDir(t, "app"), "one")
	g := te.drv.guest(sb.ID)
	g.setFiles(map[string]string{claudeFileOf(home, sb.Workdir): body})
	e, _ := te.mi.lookup("one")
	te.mi.mu.Lock()
	rt := e.rt
	te.mi.mu.Unlock()
	te.mi.stopForDisk(e, rt, "disk error")
	got := te.get("one")
	if got.State != StateStopped || got.Error != "disk error" || got.HistoryGap == "" {
		t.Errorf("the sandbox = %+v", got)
	}
	if n := len(g.ops(guestproto.OpFilesGet)); n != 0 {
		t.Errorf("the stop read the conversations %d times", n)
	}
}
