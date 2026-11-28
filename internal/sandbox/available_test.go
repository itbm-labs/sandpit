package sandbox

import (
	"slices"
	"testing"
)

// TestAvailableAgents checks the agents that a sandbox can use. Change the
// table only in the change that adds support for an agent.
func TestAvailableAgents(t *testing.T) {
	want := []string{"claude", "codex", "gemini", "shell"}
	if got := availableAgents(); !slices.Equal(got, want) {
		t.Fatalf("availableAgents = %v, want %v", got, want)
	}
	cases := []struct {
		name string
		code string
		msg  string
	}{
		{"claude", "", ""},
		{"codex", "", ""},
		{"gemini", "", ""},
		{"shell", "", ""},
		{"copilot", CodeNotImplemented, "The copilot agent comes in phase 2 of the Sandpit roadmap."},
		{"opencode", CodeNotImplemented, "The opencode agent comes in phase 2 of the Sandpit roadmap."},
		{"kiro", CodeNotImplemented, "The kiro agent comes in phase 2 of the Sandpit roadmap."},
		{"nosuch", CodeInvalid, `unknown agent "nosuch"`},
	}
	for _, c := range cases {
		ag, err := lookupAgent(c.name)
		switch {
		case c.code == "" && (err != nil || ag.Name != c.name || !ag.Available()):
			t.Errorf("%s: agent %q, err %v", c.name, ag.Name, err)
		case c.code != "" && (err == nil || err.Code != c.code || err.Message != c.msg):
			t.Errorf("%s: err %+v, want %s %q", c.name, err, c.code, c.msg)
		}
		if err != nil && err.Code == CodeInvalid && err.Hint != "Use one of the agents: claude, codex, gemini, shell." {
			t.Errorf("%s: hint %q", c.name, err.Hint)
		}
	}
}

// TestAvailableServices checks the credential services that a sandbox
// gets. Change the table only in the change that adds support for a
// service.
func TestAvailableServices(t *testing.T) {
	cases := []struct {
		in, ok, skipped []string
	}{
		{nil, nil, nil},
		{[]string{"anthropic", "github"}, []string{"anthropic", "github"}, nil},
		{
			[]string{"anthropic", "aws", "copilot", "github", "google", "groq", "kiro", "mistral", "openai", "openrouter", "xai"},
			[]string{"anthropic", "aws", "copilot", "github", "google", "groq", "kiro", "mistral", "openai", "openrouter", "xai"},
			nil,
		},
		{[]string{"github", "copilot", "copilot"}, []string{"github", "copilot"}, nil},
		{[]string{"aws", "aws", "openai", "openai", "nosuch"}, []string{"aws", "openai"}, []string{"nosuch"}},
		{[]string{"nosuch\x1b[31m", "github"}, []string{"github"}, []string{"nosuch [31m"}},
	}
	for _, c := range cases {
		ok, skipped := availableServices(c.in)
		if !slices.Equal(ok, c.ok) || !slices.Equal(skipped, c.skipped) {
			t.Errorf("availableServices(%q) = %q, %q; want %q, %q", c.in, ok, skipped, c.ok, c.skipped)
		}
	}
}
