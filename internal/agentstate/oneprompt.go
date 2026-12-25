package agentstate

import (
	"path"
	"slices"
	"strings"
)

// onePromptArgs are the arguments that make an agent program run one prompt
// and then end. An argument with "=" at the end can have a value.
var onePromptArgs = map[string][]string{
	"claude":       {"-p", "--print"},
	"codex":        {"exec", "e"},
	"gemini":       {"-p", "--prompt", "--prompt="},
	"copilot":      {"-p", "--prompt", "--prompt="},
	"opencode":     {"run"},
	"kiro-cli":     {"--no-interactive"},
	"kiro":         {"--no-interactive"},
	"docker-agent": {"--exec", "exec"},
	"cagent":       {"--exec", "exec"},
	"agy":          {"-p"},
	"cursor-agent": {"-p", "--print"},
	"droid":        {"exec"},
	"goose":        {"run"},
	"grok":         {"-p"},
	"pi":           {"-p", "--print"},
}

// RunsOnePrompt tells if argv runs an agent program that does not talk with
// the user: it works on one prompt and then ends, for example "claude -p".
// See Tracker.OnePrompt.
func RunsOnePrompt(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	args := onePromptArgs[path.Base(argv[0])]
	for _, a := range argv[1:] {
		if a == "--" {
			return false
		}
		if slices.ContainsFunc(args, func(want string) bool {
			return a == want || strings.HasSuffix(want, "=") && strings.HasPrefix(a, want)
		}) {
			return true
		}
	}
	return false
}
