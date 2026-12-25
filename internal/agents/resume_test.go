package agents

import (
	"slices"
	"strings"
	"testing"
)

func TestResumeTable(t *testing.T) {
	for _, a := range Builtin() {
		if a.Name == "shell" {
			if a.Resume != nil {
				t.Error("the shell has a resume adapter")
			}
			continue
		}
		if a.Resume == nil {
			t.Errorf("%s: no resume adapter", a.Name)
			continue
		}
		if a.Name == "droid" {
			// droid exec continues only a session with a given ID.
			if argv, ok := a.ResumePromptArgv("fix the tests"); ok || len(a.Resume.Args) == 0 {
				t.Errorf("droid: ResumePromptArgv = %q, resume %q", argv, a.Resume.Args)
			}
			continue
		}
		argv, ok := a.ResumePromptArgv("fix the tests")
		if !ok || !slices.Contains(argv, "fix the tests") || slices.Contains(argv, PromptPlaceholder) {
			t.Errorf("%s: ResumePromptArgv = %q, %v", a.Name, argv, ok)
		}
		// The prompt command that continues is the prompt command with more
		// arguments, in the same order.
		i := 0
		for _, arg := range a.Resume.Prompt {
			if i < len(a.Prompt) && a.Prompt[i] == arg {
				i++
			}
		}
		if i != len(a.Prompt) || len(a.Resume.Prompt) <= len(a.Prompt) {
			t.Errorf("%s: the resume prompt %q does not extend %q", a.Name, a.Resume.Prompt, a.Prompt)
		}
		for _, f := range a.Conversations("/home/agent/w", false) {
			if f.Glob == "" || strings.HasPrefix(f.Glob, "/") || strings.HasPrefix(f.Glob, "~") {
				t.Errorf("%s: bad path %q", a.Name, f.Glob)
			}
		}
	}
}

func TestResumeArgs(t *testing.T) {
	a, _ := Lookup("codex")
	got, ok := a.ResumeArgs(a.Command, []string{"--model", "x"})
	if want := []string{"resume", "--last", "--include-non-interactive", "--model", "x"}; !ok || !slices.Equal(got, want) {
		t.Errorf("ResumeArgs = %q, %v, want %q", got, ok, want)
	}
	// The arguments of the user are the resume.
	if got, ok := a.ResumeArgs(a.Command, []string{"resume", "id"}); !ok || !slices.Equal(got, []string{"resume", "id"}) {
		t.Errorf("ResumeArgs with resume = %q, %v", got, ok)
	}
	if got, ok := a.ResumeArgs([]string{"/usr/local/bin/codex"}, nil); !ok || len(got) != 3 {
		t.Errorf("ResumeArgs of a full path = %q, %v", got, ok)
	}
	if _, ok := a.ResumeArgs([]string{"sh", "-c", "codex"}, nil); ok {
		t.Error("ResumeArgs accepts the command of another program")
	}
	if _, ok := (Agent{Command: []string{"x"}}).ResumeArgs([]string{"x"}, nil); ok {
		t.Error("ResumeArgs of an agent with no adapter")
	}
	// The results are copies.
	got[0] = "evil"
	if b, _ := Lookup("codex"); b.Resume.Args[0] != "resume" {
		t.Error("ResumeArgs returns shared data")
	}
}

func TestConversations(t *testing.T) {
	const cli = `"entrypoint":"cli"`
	for _, tc := range []struct {
		agent, dir string
		want       ConversationFile
	}{
		{"claude", "/home/Ann/my_app.v2", ConversationFile{Glob: ".claude/projects/-home-Ann-my-app-v2/*.jsonl", Contains: cli}},
		// "é" is one UTF-16 unit, and the emoji is two.
		{"claude", "/w/é\U0001F600", ConversationFile{Glob: ".claude/projects/-w----/*.jsonl", Contains: cli}},
		{"claude", "/" + strings.Repeat("a", 250), ConversationFile{Glob: ".claude/projects/-" + strings.Repeat("a", 199) + "*/*.jsonl", Contains: cli}},
		{"codex", `/w/a "b" & c`, ConversationFile{Glob: ".codex/sessions/*/*/*/rollout-*.jsonl", Contains: `"cwd":"/w/a \"b\" & c"`, Head: 64 << 10}},
		{"gemini", "/w", ConversationFile{Glob: ".gemini/tmp/*/.project_root", Equal: "/w", With: "chats/session-*"}},
	} {
		a, _ := Lookup(tc.agent)
		if got := a.Conversations(tc.dir, false); len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s %s: %+v, want %+v", tc.agent, tc.dir, got, tc.want)
		}
	}
	a, _ := Lookup("claude")
	if got := a.Conversations("", false); got != nil {
		t.Errorf("no folder: %+v", got)
	}
	// A prompt can also continue a conversation of a script.
	if got := a.Conversations("/w", true); len(got) != 1 || got[0].Contains != "" {
		t.Errorf("prompt: %+v", got)
	}
	k, _ := Lookup("kiro")
	if got := k.Conversations("/w", false); got != nil {
		t.Errorf("kiro: %+v", got)
	}
}
