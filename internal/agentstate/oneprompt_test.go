package agentstate

import (
	"strings"
	"testing"
)

func TestRunsOnePrompt(t *testing.T) {
	for line, want := range map[string]bool{
		"claude --dangerously-skip-permissions -p fix":         true,
		"/usr/local/bin/claude --print fix":                    true,
		"claude --dangerously-skip-permissions":                false,
		"claude fix the -parser":                               false,
		"claude -- -p":                                         false,
		"codex exec --skip-git-repo-check fix":                 true,
		"codex --yolo e fix":                                   true,
		"codex fix":                                            false,
		"codex -- exec":                                        false,
		"gemini --yolo --prompt=fix":                           true,
		"gemini --yolo -i fix":                                 false,
		"copilot --yolo -p fix":                                true,
		"opencode run fix":                                     true,
		"opencode":                                             false,
		"kiro-cli chat --no-interactive --trust-all-tools fix": true,
		"kiro-cli chat --trust-all-tools":                      false,
		"docker-agent run --exec --yolo --last a.yaml fix":     true,
		"docker-agent run --yolo a.yaml":                       false,
		"cagent exec a.yaml fix":                               true,
		"agy --dangerously-skip-permissions -p fix":            true,
		"agy --dangerously-skip-permissions":                   false,
		"cursor-agent --force --trust --approve-mcps -p fix":   true,
		"cursor-agent --force --trust --approve-mcps":          false,
		"droid exec --skip-permissions-unsafe fix":             true,
		"droid --auto high":                                    false,
		"goose run -t fix":                                     true,
		"goose session":                                        false,
		"grok --always-approve -p fix":                         true,
		"grok --always-approve":                                false,
		"pi --approve -p fix":                                  true,
		"pi --approve":                                         false,
		"make -p":                                              false,
		"bash -c claude":                                       false,
	} {
		if got := RunsOnePrompt(strings.Fields(line)); got != want {
			t.Errorf("RunsOnePrompt(%q) = %v", line, got)
		}
	}
	if RunsOnePrompt(nil) {
		t.Error("no command runs one prompt")
	}
}
