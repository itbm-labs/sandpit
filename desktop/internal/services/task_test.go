package services

import (
	"context"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestTasks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.set.Task
	repo := t.TempDir()
	count := 2
	task, err := s.Create(ctx, api.TaskCreate{Prompt: "Fix it", Name: ptr("fix"), Agents: &[]string{"claude", "codex"}, Count: &count, Sandbox: api.SandboxCreate{Workspace: &repo}})
	if err != nil || len(task.Attempts) != 4 {
		t.Fatalf("Create = %+v, %v", task, err)
	}
	if list, _ := e.set.App.RecentFolders(ctx); !slices.Contains(list, repo) {
		t.Errorf("the folder of the task is not in the last folders: %q", list)
	}
	if list, err := s.List(ctx); err != nil || len(list) != 1 {
		t.Errorf("List = %v, %v", list, err)
	}
	e.srv.SetTaskText(1, "diff:2", "delta")
	if p, err := s.Diff(ctx, "fix", 1, 2); err != nil || p.Text != "delta" {
		t.Errorf("Diff = %+v, %v", p, err)
	}
	if b, err := s.Pick(ctx, "fix", 2, "mine"); err != nil || b.Branch != "mine" {
		t.Errorf("Pick = %+v, %v", b, err)
	}
	if err := s.Remove(ctx, "fix", false); errCode(err) != CodeConflict {
		t.Errorf("Remove of a task that runs = %v", err)
	}
	if _, err := s.Stop(ctx, "fix", -1); errCode(err) != CodeInvalid {
		t.Errorf("Stop of the attempt -1 = %v", err)
	}
	if got, err := s.Stop(ctx, "fix", 0); err != nil || got.Active {
		t.Errorf("Stop = %+v, %v", got, err)
	}
	if err := s.Remove(ctx, "fix", false); err != nil {
		t.Error(err)
	}
	for name, req := range map[string]api.TaskCreate{
		"no prompt":       {Prompt: " \n", Sandbox: api.SandboxCreate{Agent: "claude", Workspace: &repo}},
		"no agent":        {Prompt: "x", Sandbox: api.SandboxCreate{Workspace: &repo}},
		"relative folder": {Prompt: "x", Sandbox: api.SandboxCreate{Agent: "claude", Workspace: ptr("src")}},
	} {
		if _, err := s.Create(ctx, req); errCode(err) != CodeInvalid {
			t.Errorf("Create with %s = %v", name, err)
		}
	}
	for _, n := range []int{0, -1, maxTaskAttempt + 1} {
		if _, err := s.Diff(ctx, "fix", n, 0); errCode(err) != CodeInvalid {
			t.Errorf("Diff of the attempt %d = %v", n, err)
		}
	}
}

func TestTaskLog(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.set.Task
	e.srv.SetTasks(api.Task{Id: "0123456789ab", Name: "fix", Attempts: []api.TaskAttempt{{Number: 1, Agent: "claude", Sandbox: "fix-1", State: api.TaskStateRunning}}})
	log := func(text string, offset int64) *TaskLog {
		t.Helper()
		e.srv.SetTaskText(1, "log", text)
		got, err := s.Log(ctx, "fix", 1, false, offset)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// The first two bytes of a character wait for the third one.
	text := "\x1b[32mdone\x1b[0m \u20ac"
	if got := log(text[:len(text)-1], 0); got.Text != "done " || got.Next != int64(len(text)-3) || got.Skipped != 0 {
		t.Errorf("Log = %+v", got)
	}
	if got := log(text, int64(len(text)-3)); got.Text != "\u20ac" || got.Next != int64(len(text)) {
		t.Errorf("the next part = %+v", got)
	}
	// Also a part of an escape sequence or of a line end waits, and when there
	// is no other new output.
	for _, end := range []string{"\x1b", "\x1b[", "\x1b[1;3", "\r", "\xe2\x82"} {
		if got := log("one"+end, 0); got.Text != "one" || got.Next != 3 {
			t.Errorf("Log with the end %q = %+v", end, got)
		}
		if got := log("one"+end, 3); got.Text != "" || got.Next != 3 || got.Skipped != 0 {
			t.Errorf("only the end %q = %+v", end, got)
		}
	}
	// A long output gives its end, from the start of a line.
	long := strings.Repeat("a line of text\n", maxTaskLog/10)
	got := log(long, 0)
	if got.Next != int64(len(long)) || got.Skipped+int64(len(got.Text)) != got.Next || !strings.HasPrefix(got.Text, "a line") || len(got.Text) < maxTaskLog/2 {
		t.Errorf("a long log: next %d, skipped %d, %d bytes", got.Next, got.Skipped, len(got.Text))
	}
	if _, err := s.Log(ctx, "fix", 1, false, -1); errCode(err) != CodeInvalid {
		t.Errorf("a negative offset = %v", err)
	}
}

func TestPlainLog(t *testing.T) {
	for in, want := range map[string]string{
		"a\tb\r\nc\rd":                  "a\tb\nc\nd",
		"\x1b[1;31mred\x1b[0m":          "red",
		"\x1b]0;title\x07text":          "text",
		"\x1b]8;;https://x\x1b\\link":   "link",
		"\x1b(Bx\x1b=y":                 "xy",
		"bell\x07 \x9b \u202e \xff end": "bell        end",
	} {
		if got := plainLog([]byte(in)); got != want {
			t.Errorf("plainLog(%q) = %q, want %q", in, got, want)
		}
	}
}

// FuzzPlainLog checks that the output of an attempt has no character that a
// page must not get.
func FuzzPlainLog(f *testing.F) {
	for _, s := range []string{"text\r\n", "\x1b[31mred", "\x1b]0;" + strings.Repeat("x", 600), "\x1b\x1b[", "\xe2\x82", "\u202e"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		got := plainLog(b)
		if !utf8.ValidString(got) || hasControl(strings.NewReplacer("\n", "", "\t", "").Replace(got)) {
			t.Fatalf("plainLog(%q) = %q", b, got)
		}
		if k := cutEnd(b); k < 0 || k > min(80, len(b)) {
			t.Fatalf("cutEnd(%q) = %d", b, k)
		}
	})
}

// An older daemon does not know the task endpoints.
func TestTaskErrorOfOldDaemon(t *testing.T) {
	old := &client.Error{Status: 404, Code: client.CodeNotFound, Message: "no API endpoint GET /v1/tasks"}
	if err := taskError(old); errCode(err) != CodeNotImplemented {
		t.Errorf("taskError = %v", err)
	}
	if err := taskError(nil); err != nil {
		t.Errorf("taskError(nil) = %v", err)
	}
}
