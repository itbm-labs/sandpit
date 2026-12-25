package services

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

const talk = `{"type":"user","entrypoint":"cli","timestamp":"2026-12-25T10:00:00Z","message":{"content":"fix\u001b[31m the test"}}
{"type":"assistant","timestamp":"2026-12-25T10:00:05Z","message":{"content":[{"type":"text","text":"I run it."},{"type":"tool_use","name":"Bash","input":{"command":"npm test"}}]}}
{"type":"user","timestamp":"2026-12-25T10:00:09Z","message":{"content":[{"type":"tool_result","is_error":true,"content":"1 failed"}]}}
`

const talkID = "3f9a2c41d0be"

// addTalk adds a conversation of claude in the folder ws.
func (e *env) addTalk(id, ws string, mod ...func(*api.HistoryEntry)) {
	h := api.HistoryEntry{Id: id, Agent: "claude", Session: "0b6ec1d2-9a47-4f0e-8d1c-52a7c6f3e901", Sandbox: "old", SandboxId: "sb-old", CanContinue: true, Transcript: true, SizeBytes: 12 << 10}
	if ws != "" {
		h.Workspace = &ws
	}
	for _, m := range mod {
		m(&h)
	}
	e.srv.AddHistory(h, talk)
}

func TestHistoryTranscript(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.addTalk(talkID, "/src/app")
	e.addTalk("aaaa2c41d0be", "", func(h *api.HistoryEntry) { h.Agent, h.Transcript = "gemini", false })

	list, err := e.set.History.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %v, %v", list, err)
	}
	got, err := e.set.History.Transcript(ctx, talkID)
	if err != nil {
		t.Fatal(err)
	}
	want := []TranscriptItem{
		{Kind: "user", Time: "2026-12-25T10:00:00Z", Text: "fix[31m the test"},
		{Kind: "agent", Time: "2026-12-25T10:00:05Z", Text: "I run it."},
		{Kind: "tool", Time: "2026-12-25T10:00:05Z", Tool: "Bash", Text: "npm test"},
		{Kind: "result", Time: "2026-12-25T10:00:09Z", Text: "1 failed", Failed: true},
	}
	if !slices.Equal(got.Items, want) || got.Earlier != 0 {
		t.Errorf("Transcript = %+v", got)
	}
	clip := &fakeClipboard{}
	e.set.History.d.Clipboard = clip
	if err := e.set.History.Copy(ctx, talkID); err != nil || clip.text != talk {
		t.Errorf("Copy = %q, %v", clip.text, err)
	}
	clip.none = true
	if err := e.set.History.Copy(ctx, talkID); errCode(err) != CodeUnavailable {
		t.Errorf("Copy with no clipboard = %v", err)
	}
	for id, code := range map[string]string{"aaaa2c41d0be": CodeNotImplemented, "bbbb2c41d0be": CodeNotFound, "../x": CodeInvalid} {
		if _, err := e.set.History.Transcript(ctx, id); errCode(err) != code {
			t.Errorf("Transcript(%s) = %v, want %s", id, err, code)
		}
	}
	old := &client.Error{Status: 404, Code: client.CodeNotFound, Message: "no API endpoint GET /v1/history"}
	if err := historyError(old); errCode(err) != CodeNotImplemented {
		t.Errorf("an old daemon: %v", err)
	}
}

func talkArchive(t testing.TB, name, text string) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(text))}); err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(text))
	_ = w.Close()
	return &b
}

const talkFile = ".claude/projects/-src-app/0b6ec1d2-9a47-4f0e-8d1c-52a7c6f3e901.jsonl"

func TestHistoryTranscriptLimits(t *testing.T) {
	line := `{"type":"user","message":{"content":"` + strings.Repeat("ä", 40<<10) + `"}}` + "\n"
	got, err := readTranscript("claude", talkArchive(t, talkFile, strings.Repeat(line, 100)))
	if err != nil {
		t.Fatal(err)
	}
	size := 0
	for _, it := range got.Items {
		size += len(it.Text)
		if len(it.Text) > maxTranscriptText || it.Cut == 0 {
			t.Fatalf("an item of %d bytes, cut %d", len(it.Text), it.Cut)
		}
	}
	if size > maxTranscriptBytes || got.Earlier == 0 || got.Earlier+len(got.Items) != 100 {
		t.Errorf("%d bytes, %d items, %d earlier", size, len(got.Items), got.Earlier)
	}
	// A file of a subagent is not the conversation.
	if _, err := readTranscript("claude", talkArchive(t, strings.TrimSuffix(talkFile, ".jsonl")+"/subagents/agent-1.jsonl", talk)); err == nil {
		t.Error("no error for an archive with no main file")
	}
}

func TestHistoryExport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.addTalk(talkID, "")
	if p, err := e.set.History.Export(ctx, talkID, ExportMarkdown); p != "" || err != nil {
		t.Errorf("a cancel = %q, %v", p, err)
	}
	dir := t.TempDir()
	e.dialogs.pick = filepath.Join(dir, "a.md")
	if p, err := e.set.History.Export(ctx, talkID, ExportMarkdown); p != e.dialogs.pick || err != nil {
		t.Fatalf("Export = %q, %v", p, err)
	}
	if b, _ := os.ReadFile(e.dialogs.pick); string(b) != talk {
		t.Errorf("the file has %q", b)
	}
	if fi, err := os.Stat(e.dialogs.pick); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("the file %v, %v", fi, err)
	}
	if _, err := e.set.History.Export(ctx, "cccc2c41d0be", ExportFiles); errCode(err) != CodeNotFound {
		t.Errorf("an unknown conversation: %v", err)
	}
	if _, err := e.set.History.Export(ctx, talkID, "pdf"); errCode(err) != CodeInvalid {
		t.Errorf("an unknown format: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("the folder has %v", left)
	}
	if want := []string{"conversation-" + talkID + ".md", "conversation-" + talkID + ".md", "conversation-cccc2c41d0be.tar"}; !slices.Equal(e.dialogs.names, want) {
		t.Errorf("names %q", e.dialogs.names)
	}
}

func TestHistoryRemove(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.addTalk(talkID, "")
	e.addTalk("aaaa2c41d0be", "")
	if err := e.set.History.Remove(ctx, []string{talkID, "x"}); errCode(err) != CodeInvalid {
		t.Errorf("Remove with a bad ID = %v", err)
	}
	if err := e.set.History.Remove(ctx, []string{talkID, "dddd2c41d0be"}); err != nil {
		t.Error(err)
	}
	if ids := e.srv.HistoryIDs(); !slices.Equal(ids, []string{"aaaa2c41d0be"}) {
		t.Errorf("left %q", ids)
	}
}

func TestHistoryContinueIn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.addTalk(talkID, "/src/app")
	stopped := e.srv.AddSandbox(api.Sandbox{Name: "stopped", Agent: "claude", State: api.SandboxStateStopped})
	running := e.srv.AddSandbox(api.Sandbox{Name: "running", Agent: "claude", State: api.SandboxStateRunning})
	other := e.srv.AddSandbox(api.Sandbox{Name: "other", Agent: "codex", State: api.SandboxStateStopped})
	kits := e.srv.AddSandbox(api.Sandbox{Name: "kits", Agent: "claude", State: api.SandboxStateStopped, Kit: &api.SandboxKitSummary{}})

	got, err := e.set.History.ContinueIn(ctx, talkID, stopped.Id)
	if err != nil || !got.Opens || got.Had || got.Sandbox != stopped.Id {
		t.Errorf("a stopped sandbox: %+v, %v", got, err)
	}
	got, err = e.set.History.ContinueIn(ctx, talkID, running.Id)
	if err != nil || got.Opens || got.Had {
		t.Errorf("a running sandbox: %+v, %v", got, err)
	}
	if ids := e.srv.Restored(talkID); !slices.Equal(ids, []string{stopped.Id, running.Id}) {
		t.Errorf("the sandboxes %q got the conversation", ids)
	}
	for id, code := range map[string]string{other.Id: CodeConflict, kits.Id: CodeInvalid} {
		if _, err := e.set.History.ContinueIn(ctx, talkID, id); errCode(err) != code {
			t.Errorf("ContinueIn(%s) = %v, want %s", id, err, code)
		}
		if sb, _ := e.set.Sandbox.Get(ctx, id); sb.State != api.SandboxStateStopped {
			t.Errorf("the refused sandbox %s is %s", sb.Name, sb.State)
		}
	}
}

// The sandbox of a conversation still has it: there is nothing to copy, and
// its agent opens only the last one.
func TestHistoryContinueInOwnSandbox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	own := e.srv.AddSandbox(api.Sandbox{Name: "own", Agent: "claude", State: api.SandboxStateStopped})
	at := time.Now()
	e.addTalk(talkID, "/src/app", func(h *api.HistoryEntry) { h.SandboxId, h.UpdatedAt = own.Id, at })
	e.addTalk("aaaa2c41d0be", "/src/app", func(h *api.HistoryEntry) { h.SandboxId, h.UpdatedAt = own.Id, at.Add(-time.Hour) })
	for _, tt := range []struct {
		id    string
		state api.SandboxState
		opens bool
	}{
		{talkID, api.SandboxStateStopped, true},
		{"aaaa2c41d0be", api.SandboxStateStopped, false},
		{talkID, api.SandboxStateRunning, false},
	} {
		e.srv.Lock()
		own.State = tt.state
		e.srv.Unlock()
		got, err := e.set.History.ContinueIn(ctx, tt.id, own.Id)
		if err != nil || !got.Had || got.Opens != tt.opens {
			t.Errorf("ContinueIn(%s) of a sandbox that is %s = %+v, %v", tt.id, tt.state, got, err)
		}
	}
}

func TestHistoryContinueInNew(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	e.addTemplate(officialRef(t, "claude-code"))
	ws := t.TempDir()
	e.addTalk(talkID, ws)
	e.addTalk("aaaa2c41d0be", ws, func(h *api.HistoryEntry) { h.CanContinue = false })
	e.addTalk("bbbb2c41d0be", "")

	j, err := e.set.History.ContinueInNew(ctx, talkID, "again")
	if err != nil {
		t.Fatal(err)
	}
	end := e.end(j.ID)
	if end.State != JobSucceeded || !end.Continue || end.Name != "again" {
		t.Fatalf("the job %+v, %+v", end, end.Error)
	}
	if ids := e.srv.Restored(talkID); !slices.Equal(ids, []string{end.Sandbox}) {
		t.Errorf("the sandboxes %q got the conversation", ids)
	}
	for id, code := range map[string]string{"aaaa2c41d0be": CodeConflict, "bbbb2c41d0be": CodeInvalid} {
		if _, err := e.set.History.ContinueInNew(ctx, id, ""); errCode(err) != code {
			t.Errorf("ContinueInNew(%s) = %v, want %s", id, err, code)
		}
	}

	// With no name, the daemon gives the sandbox that exists. It does not get
	// the conversation.
	req := api.SandboxCreate{Agent: "claude", Workspace: &ws}
	if first, err := e.set.Job.CreateSandbox(ctx, req, NetworkDefault); err != nil {
		t.Fatal(err)
	} else if end := e.end(first.ID); end.State != JobSucceeded {
		t.Fatalf("the job %+v, %+v", end, end.Error)
	}
	if j, err := e.set.History.ContinueInNew(ctx, talkID, ""); errCode(err) != CodeConflict {
		t.Errorf("ContinueInNew with a second sandbox = %+v, %v", j, err)
	}
	if ids := e.srv.Restored(talkID); len(ids) != 1 {
		t.Errorf("the sandboxes %q got the conversation", ids)
	}

	// The conversation goes while the daemon makes the sandbox: the new
	// sandbox does not stay.
	n := e.sandboxes()
	if j, err = e.set.History.ContinueInNew(ctx, talkID, "third"); err != nil {
		t.Fatal(err)
	}
	if err := e.set.History.Remove(ctx, []string{talkID}); err != nil {
		t.Fatal(err)
	}
	if end := e.end(j.ID); end.State != JobFailed || end.Continue || !strings.Contains(end.Error.Message, "cannot copy the conversation") {
		t.Errorf("the job %+v, %+v", end, end.Error)
	}
	if got := e.sandboxes(); got != n {
		t.Errorf("%d sandboxes, want %d", got, n)
	}
}

func FuzzReadTranscript(f *testing.F) {
	f.Add("claude", talkFile, []byte(talk))
	f.Add("codex", ".codex/sessions/2026/12/25/rollout-2026-12-25T10-00-00-0b6ec1d2-9a47-4f0e-8d1c-52a7c6f3e901.jsonl", []byte(`{"type":"event_msg","payload":{"type":"user_message","message":"hi"}}`))
	f.Fuzz(func(t *testing.T, agent, name string, text []byte) {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		if w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(text))}) != nil {
			return
		}
		_, _ = w.Write(text)
		_ = w.Close()
		got, err := readTranscript(agent, &b)
		if err != nil {
			return
		}
		for _, it := range got.Items {
			if it.Kind == "" || len(it.Text) > maxTranscriptText || hasControl(strings.NewReplacer("\n", "", "\t", "").Replace(it.Text)) {
				t.Errorf("the item %+v is not clean", it)
			}
			if _, err := time.Parse(time.RFC3339, it.Time); it.Time != "" && err != nil {
				t.Error(err)
			}
		}
	})
}
