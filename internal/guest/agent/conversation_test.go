//go:build linux

package agent

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func newSearch() *conversationSearch {
	return &conversationSearch{end: time.Now().Add(time.Minute), names: conversationNames, files: conversationFiles, bytes: conversationBytes}
}

func TestConversationSearch(t *testing.T) {
	home := t.TempDir()
	for p, data := range map[string]string{
		".claude/projects/-home-agent-w1/a.jsonl":           `{"type":"user"}`,
		".claude/projects/-home-agent-empty/a.jsonl":        "",
		".codex/sessions/2026/12/24/rollout-1.jsonl":        `{"payload":{"cwd":"/home/agent/other"}}`,
		".codex/sessions/2026/12/25/rollout-2.jsonl":        `{"payload":{"cwd":"/home/agent/w1"}}`,
		".gemini/tmp/w1/.project_root":                      "/home/agent/w1\n",
		".gemini/tmp/w1/chats/session-1.jsonl":              "{}",
		".gemini/tmp/w10/.project_root":                     "/home/agent/w10",
		".gemini/tmp/new/.project_root":                     "/home/agent/new",
		".local/share/opencode/opencode.db":                 strings.Repeat("x", 300<<10) + "ses_1234globalslug/home/agent/w1title",
		".local/share/opencode/other.db":                    "project" + strings.Repeat(".", 400) + "/home/agent/w1",
		".copilot/session-state/1/events.jsonl":             "{}",
		".codex/sessions/2026/12/26/rollout-link-dir.jsonl": "",
	} {
		p = filepath.Join(home, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	claude := func(dir string) guestproto.ConversationFind {
		return guestproto.ConversationFind{Glob: ".claude/projects/" + dir + "/*.jsonl"}
	}
	codex := func(cwd string) guestproto.ConversationFind {
		return guestproto.ConversationFind{Glob: ".codex/sessions/*/*/*/rollout-*.jsonl", Contains: `"cwd":"` + cwd + `"`, Head: 1 << 10}
	}
	gemini := func(cwd string) guestproto.ConversationFind {
		return guestproto.ConversationFind{Glob: ".gemini/tmp/*/.project_root", Equal: cwd, With: "chats/session-*"}
	}
	db := func(name, cwd string) guestproto.ConversationFind {
		return guestproto.ConversationFind{Glob: ".local/share/opencode/" + name, Contains: cwd, After: "ses_"}
	}
	for _, tc := range []struct {
		name  string
		finds []guestproto.ConversationFind
		want  bool
	}{
		{"claude", []guestproto.ConversationFind{claude("-home-agent-w1")}, true},
		{"claude other folder", []guestproto.ConversationFind{claude("-home-agent-w2")}, false},
		{"claude empty file", []guestproto.ConversationFind{claude("-home-agent-empty")}, false},
		{"codex", []guestproto.ConversationFind{codex("/home/agent/w1")}, true},
		{"codex other folder", []guestproto.ConversationFind{codex("/home/agent/w2")}, false},
		{"gemini", []guestproto.ConversationFind{gemini("/home/agent/w1")}, true},
		{"gemini no chat", []guestproto.ConversationFind{gemini("/home/agent/new")}, false},
		{"gemini prefix", []guestproto.ConversationFind{gemini("/home/agent/w")}, false},
		{"database", []guestproto.ConversationFind{db("opencode.db*", "/home/agent/w1")}, true},
		{"database other folder", []guestproto.ConversationFind{db("opencode.db*", "/home/agent/w2")}, false},
		{"database no session", []guestproto.ConversationFind{db("other.db", "/home/agent/w1")}, false},
		{"second item", []guestproto.ConversationFind{claude("none"), {Glob: ".copilot/session-state/*/events.jsonl"}}, true},
		{"nothing", []guestproto.ConversationFind{{Glob: ".none/*/*"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := guestproto.CheckConversationFinds(tc.finds); err != nil {
				t.Fatal(err)
			}
			got, err := newSearch().find(home, tc.finds)
			if err != nil || got != tc.want {
				t.Errorf("find() = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

// A text is found also where two reads of the file meet.
func TestConversationContainsAcrossReads(t *testing.T) {
	want, after := []byte("/home/agent/w1"), []byte("ses_")
	for shift := -300; shift <= 20; shift += 7 {
		data := bytes.Repeat([]byte{'.'}, 256<<10+conversationAfter+len(want)+shift)
		data = append(data, "ses_0001slug/home/agent/w1title"...)
		data = append(data, bytes.Repeat([]byte{'.'}, 1000)...)
		if ok, err := newSearch().contains(bytes.NewReader(data), want, after); !ok || err != nil {
			t.Errorf("shift %d: %v, %v", shift, ok, err)
		}
	}
}

// The files belong to the user of the agent: a pipe, a link and a folder
// must not stop the search, and it has limits.
func TestConversationHostileFiles(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(filepath.Join(dir, "folder.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.jsonl"), 0o644); err != nil {
		t.Skipf("no pipes: %v", err)
	}
	secret := filepath.Join(home, "secret")
	if err := os.WriteFile(secret, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "link.jsonl")); err != nil {
		t.Fatal(err)
	}
	finds := []guestproto.ConversationFind{{Glob: ".claude/projects/p/*.jsonl"}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if got, err := newSearch().find(home, finds); got || err != nil {
			t.Errorf("find() = %v, %v", got, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the search waits for a pipe")
	}

	s := newSearch()
	s.names = 2
	if _, err := s.find(home, finds); !errors.Is(err, errSearchLimit) {
		t.Errorf("names: %v", err)
	}
	s = newSearch()
	s.files = 1
	if _, err := s.find(home, finds); !errors.Is(err, errSearchLimit) {
		t.Errorf("files: %v", err)
	}
	s = newSearch()
	s.bytes = 1
	if _, err := s.find(home, []guestproto.ConversationFind{{Glob: "secret", Contains: "none"}}); !errors.Is(err, errSearchLimit) {
		t.Errorf("bytes: %v", err)
	}
	s = newSearch()
	s.end = time.Now().Add(-time.Second)
	if _, err := s.find(home, finds); !errors.Is(err, errSearchLimit) {
		t.Errorf("time: %v", err)
	}
	if _, err := newSearch().find("/", finds); err == nil {
		t.Error("the search uses / as the home folder")
	}
}

// The guest agent answers the operation with the home folder of the agent
// user.
func TestAgentConversationOp(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	req := guestproto.Request{Op: guestproto.OpAgentConversation, Find: []guestproto.ConversationFind{{Glob: ".claude/projects/p/*.jsonl"}}}
	if resp := g.call(req); resp.Found {
		t.Error("a new home folder has a conversation")
	}
	p := filepath.Join(g.root, "home/agent/.claude/projects/p/a.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if resp := g.call(req); !resp.Found {
		t.Error("the conversation is not found")
	}
	req.Find[0].Glob = "../agent/x"
	if resp, err := g.client.Call(req); err == nil || resp.Found {
		t.Errorf("a path out of the home folder: %+v", resp)
	}
}

func FuzzConversationContains(f *testing.F) {
	f.Add([]byte("ses_1/home/agent/w1"), "/home/agent/w1", "ses_")
	f.Add([]byte("aaaa"), "aa", "a")
	f.Fuzz(func(t *testing.T, data []byte, want, after string) {
		if want == "" || len(want) > 64 || len(after) > 16 {
			return
		}
		got, err := newSearch().contains(bytes.NewReader(data), []byte(want), []byte(after))
		if err != nil {
			t.Fatal(err)
		}
		ref := false
		for i := 0; i+len(want) <= len(data); i++ {
			if string(data[i:i+len(want)]) == want && bytes.Contains(data[max(0, i-conversationAfter):i], []byte(after)) {
				ref = true
			}
		}
		if got != ref {
			t.Fatalf("contains(%q, %q, %q) = %v, want %v", data, want, after, got, ref)
		}
	})
}
