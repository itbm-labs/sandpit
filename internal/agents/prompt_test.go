package agents

import (
	"slices"
	"testing"
)

func TestPromptTable(t *testing.T) {
	want := map[string][]string{
		"claude":   {"claude", "--dangerously-skip-permissions", "-p", PromptPlaceholder},
		"codex":    {"codex", "exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", PromptPlaceholder},
		"gemini":   {"gemini", "--yolo", "-p", PromptPlaceholder},
		"copilot":  {"copilot", "--yolo", "--no-auto-update", "--disable-client-telemetry", "-p", PromptPlaceholder},
		"opencode": {"opencode", "run", PromptPlaceholder},
		"kiro":     {"kiro-cli", "chat", "--no-interactive", "--trust-all-tools", PromptPlaceholder},
		"docker-agent": {
			"docker-agent", "run", "--exec", "--yolo", "--last", "/etc/docker-agent/sandpit.yaml", PromptPlaceholder,
		},
		"antigravity": {"agy", "--dangerously-skip-permissions", "-p", PromptPlaceholder},
		"cursor":      {"cursor-agent", "--force", "--trust", "--approve-mcps", "-p", PromptPlaceholder},
		"droid":       {"droid", "exec", "--skip-permissions-unsafe", PromptPlaceholder},
		"goose":       {"goose", "run", "-t", PromptPlaceholder},
		"grok":        {"grok", "--always-approve", "-p", PromptPlaceholder},
		"pi":          {"pi", "--approve", "-p", PromptPlaceholder},
		"shell":       nil,
	}
	// A permission flag that has another name in the prompt command. Droid
	// does not accept --auto together with the flag that skips all checks.
	other := map[string]map[string]string{
		"droid": {"--auto": "--skip-permissions-unsafe"},
	}
	for _, a := range Builtin() {
		w, ok := want[a.Name]
		if !ok {
			t.Errorf("%s: no expected prompt command in the test", a.Name)
			continue
		}
		if !slices.Equal(a.Prompt, w) {
			t.Errorf("%s: Prompt = %q, want %q", a.Name, a.Prompt, w)
		}
		if len(a.Prompt) == 0 {
			continue
		}
		// The prompt command runs the same program as the start command,
		// and keeps each permission flag of the start command.
		if a.Prompt[0] != a.Command[0] {
			t.Errorf("%s: the prompt command runs %q, the start command %q", a.Name, a.Prompt[0], a.Command[0])
		}
		for _, f := range a.Command[1:] {
			if o := other[a.Name][f]; o != "" {
				f = o
			}
			if len(f) > 2 && f[:2] == "--" && !slices.Contains(a.Prompt, f) {
				t.Errorf("%s: the prompt command does not have the flag %s of the start command", a.Name, f)
			}
		}
		if _, ok := a.PromptArgv("fix the tests"); !ok {
			t.Errorf("%s: PromptArgv is not ok", a.Name)
		}
	}
}

func TestPromptArgv(t *testing.T) {
	a := Agent{Prompt: []string{"agent", "-p", PromptPlaceholder}}
	got, ok := a.PromptArgv("say {prompt} and \"quote\"; rm -rf /")
	if !ok || !slices.Equal(got, []string{"agent", "-p", "say {prompt} and \"quote\"; rm -rf /"}) {
		t.Errorf("PromptArgv = %q, %v", got, ok)
	}
	// The result is a copy.
	got[0] = "evil"
	if a.Prompt[0] != "agent" {
		t.Error("PromptArgv changed the adapter")
	}
	for _, bad := range [][]string{
		nil,
		{},
		{"agent", "-p"},
		{"", PromptPlaceholder},
		{"agent", PromptPlaceholder, PromptPlaceholder},
	} {
		if argv, ok := (Agent{Prompt: bad}).PromptArgv("x"); ok {
			t.Errorf("PromptArgv with Prompt %q = %q, want not ok", bad, argv)
		}
	}
	// Lookup returns a copy of the prompt command.
	c, _ := Lookup("claude")
	c.Prompt[0] = "evil"
	if again, _ := Lookup("claude"); again.Prompt[0] != "claude" {
		t.Error("Lookup returns a shared prompt command")
	}
	// A template label does not change the prompt command.
	l := c.WithLabels(map[string]string{labelCommand: `["other"]`})
	if !slices.Equal(l.Prompt, c.Prompt) {
		t.Errorf("WithLabels changed Prompt to %q", l.Prompt)
	}
}
