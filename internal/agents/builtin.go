package agents

import (
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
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
// Bash, for example Alpine, gets sh. The arguments after the command go to
// that shell, for example -c and a command line. The last item is the name
// ($0) of the script.
func ShellCommand() []string {
	return []string{"/bin/sh", "-c", `command -v bash >/dev/null 2>&1 && exec bash -l "$@"; exec sh -l "$@"`, "sh"}
}

// defaultBase is the base image of the templates in the table of the
// built-in agents: the default of the build.
var defaultBase = officialtemplates.DefaultBaseImage()

// officialRef returns the derived name of an official agent template for
// the default base image of the build. The daemon uses the name for the
// base image of its settings instead (see TemplateFor).
func officialRef(name string) string {
	ref, err := officialtemplates.RefFor(name, defaultBase)
	if err != nil {
		// The inputs are embedded and the default base is checked at
		// init, so this is a defect of the build.
		panic("agents: " + err.Error())
	}
	return ref
}

// PromptPlaceholder is the item of Agent.Prompt that the prompt replaces.
const PromptPlaceholder = "{prompt}"

// PromptArgv returns the Prompt command of the agent with prompt in the
// place of PromptPlaceholder. ok is false when the agent has no prompt
// mode, or when Prompt does not have exactly one PromptPlaceholder item.
// The command runs with no shell, so the prompt is one argument. The
// caller must refuse a prompt that starts with "-", because the agent
// can read such an argument as an option.
func (a Agent) PromptArgv(prompt string) (argv []string, ok bool) {
	if len(a.Prompt) == 0 || a.Prompt[0] == "" {
		return nil, false
	}
	n := 0
	for _, s := range a.Prompt {
		if s == PromptPlaceholder {
			n++
		}
	}
	if n != 1 {
		return nil, false
	}
	argv = slices.Clone(a.Prompt)
	for i, s := range argv {
		if s == PromptPlaceholder {
			argv[i] = prompt
		}
	}
	return argv, true
}

// builtins is the table of the built-in adapters. Set available to true
// only when this version of Sandpit supports the agent. The Template of an
// agent with an official agent template is the derived name of that
// template; the shell agent uses the base image.
var builtins = []Agent{
	{
		Name:        "claude",
		Description: "Claude Code, the coding agent of Anthropic",
		Template:    officialRef("claude-code"),
		Command:     []string{"claude", "--dangerously-skip-permissions"},
		// -p prints the answer to one prompt and ends.
		Prompt:   []string{"claude", "--dangerously-skip-permissions", "-p", PromptPlaceholder},
		Services: []string{"anthropic", "aws", "github"},
		// The API host, then the authorize and token hosts of the
		// anthropic OAuth provider, so that a login in the sandbox works.
		// console.anthropic.com is the token host of earlier versions of
		// Claude Code.
		Rules: []string{"api.anthropic.com:443", "claude.com:443", "platform.claude.com:443", "console.anthropic.com:443"},
		// The template turns off the auto-updater and the telemetry, so
		// that the agent needs only its API host. IS_SANDBOX tells Claude
		// Code that it runs in a sandbox, so that it accepts
		// --dangerously-skip-permissions when the agent is root (a root
		// daemon with a workspace that root owns). The aws service is for
		// Amazon Bedrock: the user sets CLAUDE_CODE_USE_BEDROCK=1 and
		// AWS_REGION with --env.
		Env:         map[string]string{"DISABLE_AUTOUPDATER": "1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "IS_SANDBOX": "1"},
		OAuth:       &OAuth{Service: "anthropic", Files: claudeFiles},
		MCP:         claudeMCP,
		ContextFile: ".claude/CLAUDE.md",
		Setup:       claudeSetup,
		// The session history, the task lists, the shell snapshots, the
		// feature flag cache and the credential file of Claude Code.
		StatePaths: []string{
			"~/.claude/projects", "~/.claude/todos", "~/.claude/shell-snapshots",
			"~/.claude/statsig", "~/.claude/.credentials.json",
		},
		Resume:     claudeResume,
		UserConfig: claudeConfig,
		available:  true,
	},
	{
		Name:        "codex",
		Description: "Codex CLI, the coding agent of OpenAI",
		Template:    officialRef("codex"),
		Command:     []string{"codex", "--dangerously-bypass-approvals-and-sandbox"},
		// codex exec runs one prompt and ends. With no
		// --skip-git-repo-check, it refuses a folder that is not a Git
		// repository.
		Prompt:   []string{"codex", "exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", PromptPlaceholder},
		Services: []string{"openai", "github"},
		// The API host of an API key, then the authorize and token host
		// and the API host of the openai OAuth provider (a ChatGPT
		// login).
		Rules:       []string{"api.openai.com:443", "auth.openai.com:443", "chatgpt.com:443"},
		OAuth:       &OAuth{Service: "openai", Files: codexFiles},
		MCP:         codexMCP,
		ContextFile: ".codex/AGENTS.md",
		Setup:       codexSetup,
		// The sessions, the logs, the prompt history and the credential
		// file of Codex.
		StatePaths: []string{"~/.codex/sessions", "~/.codex/log", "~/.codex/history.jsonl", "~/.codex/auth.json"},
		Resume:     codexResume,
		UserConfig: codexConfig,
		available:  true,
	},
	{
		Name:        "gemini",
		Description: "Gemini CLI, the coding agent of Google",
		Template:    officialRef("gemini"),
		Command:     []string{"gemini", "--yolo"},
		Prompt:      []string{"gemini", "--yolo", "-p", PromptPlaceholder},
		Services:    []string{"google", "github"},
		// The API host of an API key, then the authorize host, the token
		// and tokeninfo host and the Code Assist API host of the google
		// OAuth provider (a login with a Google account).
		Rules: []string{
			"generativelanguage.googleapis.com:443", "accounts.google.com:443",
			"oauth2.googleapis.com:443", "cloudcode-pa.googleapis.com:443",
		},
		OAuth:       &OAuth{Service: "google", Files: geminiFiles},
		MCP:         geminiMCP,
		ContextFile: ".gemini/GEMINI.md",
		Setup:       geminiSetup,
		// With both variables of the google service, Gemini CLI prints a
		// warning at each start and uses GOOGLE_API_KEY.
		OmitEnv: []string{"GOOGLE_API_KEY"},
		// The chat history, the OAuth credential file and the Google
		// account of the login of Gemini CLI.
		StatePaths: []string{"~/.gemini/tmp", "~/.gemini/oauth_creds.json", "~/.gemini/google_accounts.json"},
		Resume:     geminiResume,
		UserConfig: geminiConfig,
		available:  true,
	},
	{
		Name:        "shell",
		Description: "A login shell with no agent: Bash, or sh when the template has no Bash",
		Template:    defaultBase,
		Command:     ShellCommand(),
		Services:    []string{"github"},
		Rules:       []string{},
		available:   true,
	},
	{
		Name:        "copilot",
		Description: "GitHub Copilot CLI",
		Template:    officialRef("copilot"),
		Command:     []string{"copilot", "--yolo", "--no-auto-update", "--disable-client-telemetry"},
		Prompt:      []string{"copilot", "--yolo", "--no-auto-update", "--disable-client-telemetry", "-p", PromptPlaceholder},
		// The github service is for gh and Git. Copilot CLI reads its own
		// token, COPILOT_GITHUB_TOKEN, before GH_TOKEN. Both services bind
		// api.github.com; the proxy selects the owner of each request (see
		// package credentials). A request with no placeholder gets the
		// secret of the first service in this order that has a secret.
		Services: []string{"github", "copilot"},
		Rules:    []string{"api.github.com:443", "**.githubcopilot.com:443", "copilot-proxy.githubusercontent.com:443"},
		// --yolo allows all tools, paths and URLs. COPILOT_ALLOW_ALL=true
		// also trusts the working folder, so that the folder-trust prompt
		// does not appear. The template turns off the auto-updater and the
		// telemetry; the variables do the same for a copilot command that
		// the user starts in the sandbox.
		Env: map[string]string{
			"COPILOT_ALLOW_ALL":          "true",
			"COPILOT_AUTO_UPDATE":        "false",
			"COPILOT_TELEMETRY_DISABLED": "true",
		},
		MCP:         copilotMCP,
		ContextFile: ".copilot/copilot-instructions.md",
		Resume:      copilotResume,
		UserConfig:  copilotConfig,
		available:   true,
	},
	{
		Name:        "opencode",
		Description: "OpenCode, an open-source coding agent",
		Template:    officialRef("opencode"),
		Command:     []string{"opencode"},
		// opencode run runs one prompt and ends.
		Prompt: []string{"opencode", "run", PromptPlaceholder},
		// The model providers that OpenCode reads from the environment,
		// and github for gh and Git. The managed configuration of the
		// template allows all tools and turns off session sharing.
		Services: []string{"anthropic", "openai", "google", "aws", "openrouter", "groq", "mistral", "xai", "github"},
		// The model catalogue (models.opencode.ai), opencode.ai and the
		// API hosts of the model providers. As for claude, the Bedrock
		// hosts come from the policy presets.
		Rules: []string{
			"models.opencode.ai:443", "opencode.ai:443",
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
		},
		Env: map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"},
		MCP: opencodeMCP,
		// OpenCode reads ~/.claude/CLAUDE.md only when this file does not
		// exist.
		ContextFile: ".config/opencode/AGENTS.md",
		Resume:      opencodeResume,
		UserConfig:  opencodeConfig,
		available:   true,
	},
	{
		Name:        "kiro",
		Description: "Kiro CLI, the coding agent of AWS",
		Template:    officialRef("kiro"),
		Command:     []string{"kiro-cli", "chat", "--trust-all-tools"},
		Prompt:      []string{"kiro-cli", "chat", "--no-interactive", "--trust-all-tools", PromptPlaceholder},
		Services:    []string{"kiro", "github"},
		// The hosts of the kiro service. The sign-in and telemetry hosts
		// are not in the rules.
		Rules: []string{
			"q.us-east-1.amazonaws.com:443", "q.eu-central-1.amazonaws.com:443",
			"runtime.us-east-1.kiro.dev:443", "runtime.eu-central-1.kiro.dev:443",
			"management.us-east-1.kiro.dev:443", "management.eu-central-1.kiro.dev:443",
		},
		// The root-owned default settings of the template turn off the
		// auto-updater and the telemetry.
		Env: map[string]string{"KIRO_DEFAULT_SETTINGS": "/etc/kiro-cli/defaults.json"},
		MCP: kiroMCP,
		// Kiro reads each file of the steering folder.
		ContextFile: ".kiro/steering/sandpit.md",
		Setup:       kiroSetup,
		Resume:      kiroResume,
		UserConfig:  kiroConfig,
		available:   true,
	},
	{
		Name:        "docker-agent",
		Description: "Docker Agent, the open-source agent runtime of Docker",
		Template:    officialRef("docker-agent"),
		// The template makes the agent file DockerAgentFile from the
		// default agent of Docker Agent. The file also has the MCP
		// gateway (see mcp.go). --yolo allows all tool calls.
		Command: []string{"docker-agent", "run", "--yolo", DockerAgentFile},
		// --exec runs one prompt with no terminal and ends. --last prints
		// only the final answer.
		Prompt: []string{"docker-agent", "run", "--exec", "--yolo", "--last", DockerAgentFile, PromptPlaceholder},
		// The model providers that Docker Agent reads from the
		// environment, and github for gh and Git. The default agent uses
		// the first provider that has a key.
		Services: []string{"anthropic", "openai", "google", "aws", "openrouter", "groq", "mistral", "xai", "github"},
		// The API hosts of the model providers and the model catalogue
		// (models.dev). Docker Agent gets the catalogue when it starts
		// and when it selects a model. As for claude, the Bedrock hosts
		// come from the policy presets.
		Rules: []string{
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
			"models.dev:443",
		},
		// The variables turn off the telemetry, its banner and the
		// first-run tour.
		Env: map[string]string{
			"TELEMETRY_ENABLED":                  "false",
			"DOCKER_AGENT_HIDE_TELEMETRY_BANNER": "1",
			"DOCKER_AGENT_NO_TOUR":               "1",
		},
		// The default agent has "add_prompt_files: AGENTS.md", which also
		// finds the file in the home folder.
		ContextFile: "AGENTS.md",
		// Docker Agent has no MCP adapter (MCP is nil). The agent file
		// of the template reads the MCP variables of the sandbox. See
		// mcp.go.
		// The session database and the logs, and the OAuth tokens of
		// the remote MCP servers with the key that seals them.
		StatePaths: []string{"~/.cagent", "~/.config/cagent/mcp-oauth-tokens.enc", "~/.config/cagent/mcp-oauth-keyring"},
		Resume:     dockerAgentResume,
		UserConfig: dockerAgentConfig,
		available:  true,
	},
}

// DockerAgentFile is the guest path of the agent file that the official
// docker-agent template makes. The commands of the docker-agent adapter
// run it.
const DockerAgentFile = "/etc/docker-agent/sandpit.yaml"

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
	a.StatePaths = slices.Clone(a.StatePaths)
	a.Prompt = slices.Clone(a.Prompt)
	if a.OAuth != nil {
		o := *a.OAuth
		a.OAuth = &o
	}
	if a.MCP != nil {
		mc := *a.MCP
		a.MCP = &mc
	}
	if a.Setup != nil {
		st := *a.Setup
		a.Setup = &st
	}
	a.Resume = a.Resume.clone()
	a.UserConfig = a.UserConfig.clone()
	a.OmitEnv = slices.Clone(a.OmitEnv)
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

// TemplateFor returns the default template of the agent for the base image
// base, a short name or a reference, which the daemon gets from the request
// or the settings: the derived name of the official agent template of the
// agent for base, or base for an agent that uses the base image. For any
// other agent it returns Template.
func (a Agent) TemplateFor(base string) string {
	if a.Template == defaultBase {
		return officialtemplates.BaseImage(base)
	}
	if tmpl, _, ok := officialtemplates.ParseRef(a.Template); ok && officialtemplates.IsCurrent(a.Template, defaultBase) {
		if ref, err := officialtemplates.RefFor(tmpl, officialtemplates.BaseImage(base)); err == nil {
			return ref
		}
	}
	return a.Template
}
