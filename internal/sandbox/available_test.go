package sandbox

import (
	"slices"
	"testing"
)

// TestAvailableAgents checks the agents that a sandbox can use. Change the
// table only in the change that adds support for an agent.
func TestAvailableAgents(t *testing.T) {
	want := []string{"antigravity", "claude", "codex", "copilot", "cursor", "docker-agent", "droid", "gemini", "goose", "grok", "kiro", "opencode", "pi", "shell"}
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
		{"copilot", "", ""},
		{"opencode", "", ""},
		{"kiro", "", ""},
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
		if err != nil && err.Code == CodeInvalid && err.Hint != "Use one of the agents: antigravity, claude, codex, copilot, cursor, docker-agent, droid, gemini, goose, grok, kiro, opencode, pi, shell." {
			t.Errorf("%s: hint %q", c.name, err.Hint)
		}
	}
}

// TestUnknownAgentHint checks that the hint for an unknown agent has the
// agent that the user probably means.
func TestUnknownAgentHint(t *testing.T) {
	const all = "Use one of the agents: antigravity, claude, codex, copilot, cursor, docker-agent, droid, gemini, goose, grok, kiro, opencode, pi, shell."
	for name, want := range map[string]string{
		"cluade":     "Did you mean claude? " + all,
		"open-code":  "Did you mean opencode? " + all,
		"kubernetes": all,
	} {
		if _, err := lookupAgent(name); err == nil || err.Hint != want {
			t.Errorf("%s: %+v, want the hint %q", name, err, want)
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
			[]string{"anthropic", "aws", "copilot", "cursor", "factory", "github", "google", "groq", "kiro", "mistral", "openai", "openrouter", "xai"},
			[]string{"anthropic", "aws", "copilot", "cursor", "factory", "github", "google", "groq", "kiro", "mistral", "openai", "openrouter", "xai"},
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
