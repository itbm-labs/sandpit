package agents

import (
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Label names. They are the same as the constants of package templates,
// which this package does not import.
const (
	labelCommand  = "io.sandpit.agent.command"
	labelServices = "io.sandpit.agent.services"
	labelRules    = "io.sandpit.agent.rules"
	labelEnv      = "io.sandpit.agent.env"

	// maxLabelLen limits the size of a label value that WithLabels reads.
	maxLabelLen = 64 << 10
	// maxItems limits the entries of one label.
	maxItems = 256
)

// ShellCommand returns the command of the shell agent. A template with no
// Bash, for example Alpine, gets sh.
func ShellCommand() []string {
	return []string{"/bin/sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash -l; exec sh -l"}
}

// builtins is the table of the built-in adapters. Set available to true
// only when this version of Sandpit supports the agent.
var builtins = []Agent{
	{
		Name:        "claude",
		Description: "Claude Code, the coding agent of Anthropic",
		Template:    "ghcr.io/sandpit/claude-code:1",
		Command:     []string{"claude", "--dangerously-skip-permissions"},
		Services:    []string{"anthropic", "aws", "github"},
		Rules:       []string{"api.anthropic.com:443"},
		// The template turns off the auto-updater and the telemetry, so
		// that the agent needs only its API host. IS_SANDBOX tells Claude
		// Code that it runs in a sandbox, so that it accepts
		// --dangerously-skip-permissions when the agent is root (a root
		// daemon with a workspace that root owns). The aws service is for
		// Amazon Bedrock: the user sets CLAUDE_CODE_USE_BEDROCK=1 and
		// AWS_REGION with --env.
		Env:       map[string]string{"DISABLE_AUTOUPDATER": "1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "IS_SANDBOX": "1"},
		Phase:     1,
		available: true,
	},
	{
		Name:        "codex",
		Description: "Codex CLI, the coding agent of OpenAI",
		Template:    "ghcr.io/sandpit/codex:1",
		Command:     []string{"codex", "--dangerously-bypass-approvals-and-sandbox"},
		Services:    []string{"openai", "github"},
		Rules:       []string{"api.openai.com:443"},
		Phase:       1,
		available:   true,
	},
	{
		Name:        "gemini",
		Description: "Gemini CLI, the coding agent of Google",
		Template:    "ghcr.io/sandpit/gemini:1",
		Command:     []string{"gemini", "--yolo"},
		Services:    []string{"google", "github"},
		Rules:       []string{"generativelanguage.googleapis.com:443"},
		Phase:       1,
		available:   true,
	},
	{
		Name:        "shell",
		Description: "A login shell with no agent: Bash, or sh when the template has no Bash",
		Template:    "ghcr.io/sandpit/base:1",
		Command:     ShellCommand(),
		Services:    []string{"github"},
		Rules:       []string{},
		Phase:       1,
		available:   true,
	},
	{
		Name:        "copilot",
		Description: "GitHub Copilot CLI",
		Command:     []string{"copilot", "--allow-all-tools"},
		Services:    []string{"github"},
		Rules:       []string{"api.githubcopilot.com:443", "*.githubcopilot.com:443"},
		Phase:       2,
		available:   false,
	},
	{
		Name:        "opencode",
		Description: "OpenCode, an open-source coding agent",
		Command:     []string{"opencode"},
		Services:    []string{"anthropic", "openai", "google", "aws", "github"},
		Rules:       []string{"opencode.ai:443", "models.dev:443"},
		Phase:       2,
		available:   false,
	},
	{
		Name:        "kiro",
		Description: "Kiro CLI, the coding agent of AWS",
		Command:     []string{"kiro-cli", "chat", "--trust-all-tools"},
		Services:    []string{"github"},
		Rules:       []string{},
		Phase:       2,
		available:   false,
	},
}

func init() {
	sort.Slice(builtins, func(i, j int) bool { return builtins[i].Name < builtins[j].Name })
}

func builtin() []Agent {
	out := make([]Agent, len(builtins))
	for i, a := range builtins {
		out[i] = a.clone()
	}
	return out
}

func lookup(name string) (Agent, bool) {
	for _, a := range builtins {
		if a.Name == name {
			return a.clone(), true
		}
	}
	return Agent{}, false
}

func (a Agent) clone() Agent {
	a.Command = slices.Clone(a.Command)
	a.Services = slices.Clone(a.Services)
	a.Rules = slices.Clone(a.Rules)
	a.Env = maps.Clone(a.Env)
	return a
}

// withLabels applies the template labels. A label that is not valid JSON
// of the right shape, or that has invalid entries, is ignored. The env
// label adds to the adapter environment; the other labels replace the
// adapter values. The name label does not change the adapter.
func withLabels(a Agent, labels map[string]string) Agent {
	a = a.clone()
	if cmd, ok := stringList(labels[labelCommand], validArg); ok && len(cmd) > 0 && cmd[0] != "" {
		a.Command = cmd
	}
	if svc, ok := stringList(labels[labelServices], validService); ok {
		a.Services = svc
	}
	if rules, ok := stringList(labels[labelRules], validRule); ok {
		a.Rules = rules
	}
	if env, ok := envMap(labels[labelEnv]); ok {
		if a.Env == nil {
			a.Env = map[string]string{}
		}
		maps.Copy(a.Env, env)
	}
	return a
}

// stringList decodes a JSON array of strings and checks each entry.
func stringList(v string, valid func(string) bool) ([]string, bool) {
	if v == "" || len(v) > maxLabelLen {
		return nil, false
	}
	var list []string
	if err := json.Unmarshal([]byte(v), &list); err != nil || list == nil || len(list) > maxItems {
		return nil, false
	}
	for _, s := range list {
		if !valid(s) {
			return nil, false
		}
	}
	return list, true
}

// envMap decodes a JSON object of strings and checks the names and values.
func envMap(v string) (map[string]string, bool) {
	if v == "" || len(v) > maxLabelLen {
		return nil, false
	}
	var env map[string]string
	if err := json.Unmarshal([]byte(v), &env); err != nil || env == nil || len(env) > maxItems {
		return nil, false
	}
	for k, val := range env {
		if !validEnvName(k) || !validArg(val) {
			return nil, false
		}
	}
	return env, true
}

// validArg accepts a command argument or an environment value: valid
// UTF-8 with no NUL byte.
func validArg(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// validService accepts a service name such as "anthropic".
func validService(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// validRule accepts a printable host pattern with no spaces. Package
// policy checks the syntax.
func validRule(s string) bool {
	if s == "" || len(s) > 300 {
		return false
	}
	for _, c := range s {
		if c > unicode.MaxASCII || !unicode.IsPrint(c) || c == ' ' {
			return false
		}
	}
	return true
}

// validEnvName accepts a POSIX environment variable name.
func validEnvName(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i, c := range s {
		switch {
		case c == '_', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
