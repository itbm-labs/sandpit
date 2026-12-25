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

// ShellCommand returns the command of the shell agent: the login shell of
// the user when it is Zsh or fish (see config.Personal), else Bash. A
// template with no Bash, for example Alpine, gets sh. The arguments after
// the command go to that shell, for example -c and a command line. The last
// item is the name ($0) of the script.
func ShellCommand() []string {
	return []string{"/bin/sh", "-c", `case "$SHELL" in */zsh|*/fish) [ -x "$SHELL" ] && exec "$SHELL" -l "$@";; esac; ` + bashCommand, "sh"}
}

// bashCommand starts Bash, or sh in a template with no Bash.
const bashCommand = `command -v bash >/dev/null 2>&1 && exec bash -l "$@"; exec sh -l "$@"`

// BashCommand is the ShellCommand of earlier versions, which did not look at
// the login shell. The state files of sandboxes can have it.
func BashCommand() []string {
	return []string{"/bin/sh", "-c", bashCommand, "sh"}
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
		// The variables turn off the auto-updater, the telemetry and the
		// automatic download of the official plugin marketplace, so that
		// the agent needs only its API host. A user who adds a marketplace
		// gets it with HTTPS, because no rule allows SSH to github.com. The
		// connectors of a claude.ai account act outside the sandbox (mail,
		// files), so the user turns them on with --env. An existing
		// template also gets the variables that its label does not have.
		// IS_SANDBOX tells Claude Code that it runs in a sandbox, so that
		// it accepts --dangerously-skip-permissions when the agent is root
		// (a root daemon with a workspace that root owns). The aws service
		// is for Amazon Bedrock: the user sets CLAUDE_CODE_USE_BEDROCK=1 and
		// AWS_REGION with --env.
		Env: map[string]string{
			// The template also has these two in its label.
			"DISABLE_AUTOUPDATER": "1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
			"CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL": "1", "CLAUDE_CODE_PLUGIN_PREFER_HTTPS": "1",
			"ENABLE_CLAUDEAI_MCP_SERVERS": "false",
			"IS_SANDBOX":                  "1",
		},
		OAuth:       &OAuth{Service: "anthropic", Files: claudeFiles},
		MCP:         claudeMCP,
		Model:       claudeModel,
		ContextFile: ".claude/CLAUDE.md",
		Setup:       claudeSetup,
		// The session history, the task lists, the shell snapshots, the
		// feature flag cache and the credential file of Claude Code.
		StatePaths: []string{
			"~/.claude/projects", "~/.claude/todos", "~/.claude/shell-snapshots",
			"~/.claude/statsig", "~/.claude/.credentials.json",
		},
		PermissionFlags: []string{"--dangerously-skip-permissions"},
		Resume:          claudeResume,
		UserConfig:      claudeConfig,
		available:       true,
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
		Model:       codexModel,
		ContextFile: ".codex/AGENTS.md",
		Setup:       codexSetup,
		// The sessions, the logs, the prompt history and the credential
		// file of Codex.
		StatePaths:      []string{"~/.codex/sessions", "~/.codex/log", "~/.codex/history.jsonl", "~/.codex/auth.json"},
		PermissionFlags: []string{"--dangerously-bypass-approvals-and-sandbox"},
		Resume:          codexResume,
		UserConfig:      codexConfig,
		available:       true,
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
		StatePaths:      []string{"~/.gemini/tmp", "~/.gemini/oauth_creds.json", "~/.gemini/google_accounts.json"},
		PermissionFlags: []string{"--yolo"},
		Resume:          geminiResume,
		UserConfig:      geminiConfig,
		available:       true,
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
		Model:       copilotModel,
		ContextFile: ".copilot/copilot-instructions.md",
		// COPILOT_ALLOW_ALL has the same effect as --yolo.
		Ask:             &AskAdapter{Unset: []string{"COPILOT_ALLOW_ALL"}},
		PermissionFlags: []string{"--yolo"},
		Resume:          copilotResume,
		UserConfig:      copilotConfig,
		available:       true,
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
		Env:   map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"},
		MCP:   opencodeMCP,
		Model: opencodeModel,
		Ask:   &AskAdapter{Env: []string{"OPENCODE_PERMISSION=" + opencodeAsk}},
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
		ContextFile:     ".kiro/steering/sandpit.md",
		PermissionFlags: []string{"--trust-all-tools"},
		Setup:           kiroSetup,
		Resume:          kiroResume,
		UserConfig:      kiroConfig,
		available:       true,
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
		StatePaths:      []string{"~/.cagent", "~/.config/cagent/mcp-oauth-tokens.enc", "~/.config/cagent/mcp-oauth-keyring"},
		PermissionFlags: []string{"--yolo"},
		Resume:          dockerAgentResume,
		UserConfig:      dockerAgentConfig,
		available:       true,
	},
	{
		Name:        "antigravity",
		Description: "Antigravity CLI, the coding agent of Google for personal accounts",
		Template:    officialRef("antigravity"),
		// The template makes the command agy: a script that trusts the
		// workspace folder and selects the API key as the login.
		Command:  []string{"agy", "--dangerously-skip-permissions"},
		Prompt:   []string{"agy", "--dangerously-skip-permissions", "-p", PromptPlaceholder},
		Services: []string{"google", "github"},
		// The OAuth login of the google service belongs to the client of
		// Gemini CLI, and Google does not accept it from this client. The
		// login of the CLI stays in the sandbox: with an OAuth binding, the
		// proxy would refuse its token requests and put the tokens of the
		// other login into its API requests.
		KeyOnly: []string{"google"},
		// The API host of an API key, then the token host and the API hosts
		// of a login with a Google account. The user opens the login page
		// in the browser of the host, so accounts.google.com is not in the
		// rules.
		Rules: []string{
			"generativelanguage.googleapis.com:443", "oauth2.googleapis.com:443",
			"cloudcode-pa.googleapis.com:443", "daily-cloudcode-pa.googleapis.com:443",
		},
		Env: map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "1"},
		MCP: antigravityMCP,
		// Antigravity reads the same global file as Gemini CLI.
		ContextFile: ".gemini/GEMINI.md",
		// The login, the sessions with their files, the prompt history, the
		// ID of the installation and the logs of the CLI.
		StatePaths: []string{
			"~/.gemini/antigravity-cli/antigravity-oauth-token", "~/.gemini/antigravity-cli/conversations",
			"~/.gemini/antigravity-cli/conversation_summaries.db", "~/.gemini/antigravity-cli/brain",
			"~/.gemini/antigravity-cli/media_cas", "~/.gemini/antigravity-cli/presence",
			"~/.gemini/antigravity-cli/history.jsonl", "~/.gemini/antigravity-cli/jetski_state.pbtxt",
			"~/.gemini/antigravity-cli/cache/agent_view_working_set.json",
			"~/.gemini/antigravity-cli/cache/default_project_id.txt",
			"~/.gemini/antigravity-cli/cache/last_conversations.json",
			"~/.gemini/antigravity-cli/installation_id", "~/.gemini/antigravity-cli/cli.log",
			"~/.gemini/antigravity-cli/log", "~/.gemini/antigravity-cli/crashes",
		},
		PermissionFlags: []string{"--dangerously-skip-permissions"},
		Resume:          antigravityResume,
		UserConfig:      antigravityConfig,
		available:       true,
	},
	{
		Name:        "cursor",
		Description: "Cursor CLI, the coding agent of Cursor",
		Template:    officialRef("cursor"),
		// The template makes the command cursor-agent: a script that sends
		// all requests to the host of the cursor service. --force allows
		// all tools, --trust trusts the workspace folder, and
		// --approve-mcps approves the MCP servers.
		Command:  []string{"cursor-agent", "--force", "--trust", "--approve-mcps"},
		Prompt:   []string{"cursor-agent", "--force", "--trust", "--approve-mcps", "-p", PromptPlaceholder},
		Services: []string{"cursor", "github"},
		// The metrics host of Cursor is not in the rules.
		Rules: []string{"api2.cursor.sh:443"},
		MCP:   cursorMCP,
		// The CLI has no instruction file in the home folder: the rules of
		// the user are in the settings of the account. So ContextFile is
		// empty.
		// The sessions, the configuration file, which has the name and the
		// e-mail address of the account, and the login of a user with no
		// API key. The command makes a new configuration file.
		StatePaths:      []string{"~/.cursor/chats", "~/.cursor/projects", "~/.cursor/cli-config.json", "~/.config/cursor/auth.json"},
		PermissionFlags: []string{"--force", "--trust", "--approve-mcps"},
		Resume:          cursorResume,
		UserConfig:      cursorConfig,
		available:       true,
	},
	{
		Name:        "droid",
		Description: "Factory Droid, the coding agent of Factory",
		Template:    officialRef("droid"),
		// The template makes the command droid: a script that trusts the
		// workspace folder. "high" is the highest autonomy level of the
		// terminal mode. Only droid exec, which runs one prompt and ends,
		// can skip all permission checks.
		Command:  []string{"droid", "--auto", "high"},
		Prompt:   []string{"droid", "exec", "--skip-permissions-unsafe", PromptPlaceholder},
		Services: []string{"factory", "github"},
		// The telemetry host of Factory is not in the rules.
		Rules:       []string{"api.factory.ai:443"},
		Env:         map[string]string{"FACTORY_DROID_AUTO_UPDATE_ENABLED": "false"},
		MCP:         droidMCP,
		ContextFile: ".factory/AGENTS.md",
		// The sessions with their index and their file copies, the prompt
		// history, the logs, the IDs of the installation and the login of
		// Droid.
		StatePaths: []string{
			"~/.factory/sessions", "~/.factory/cache", "~/.factory/snapshots", "~/.factory/state",
			"~/.factory/logs", "~/.factory/exit-spool", "~/.factory/host.json", "~/.factory/telemetry",
			"~/.factory/api-key-identity", "~/.factory/auth.v2.file", "~/.factory/auth.v2.key",
		},
		PermissionFlags:       []string{"--auto", "high"},
		PromptPermissionFlags: []string{"--skip-permissions-unsafe"},
		Resume:                droidResume,
		UserConfig:            droidConfig,
		available:             true,
	},
	{
		Name:        "goose",
		Description: "Goose, an open-source agent of the Agentic AI Foundation",
		Template:    officialRef("goose"),
		// The template makes the command goose: a script that selects the
		// model provider of the credential.
		Command: []string{"goose", "session"},
		// goose run runs one prompt and ends.
		Prompt: []string{"goose", "run", "-t", PromptPlaceholder},
		// The model providers that Goose reads from the environment, and
		// github for gh and Git.
		Services: []string{"anthropic", "openai", "google", "aws", "openrouter", "groq", "mistral", "xai", "github"},
		// The API hosts of the model providers. As for claude, the Bedrock
		// hosts come from the policy presets.
		Rules: []string{
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
		},
		// GOOSE_MODE=auto runs all tools with no approval prompts. The
		// sandbox has no keyring, so Goose keeps its secrets in a file.
		Env: map[string]string{
			"GOOSE_MODE":            "auto",
			"GOOSE_DISABLE_KEYRING": "1",
			"GOOSE_TELEMETRY_OFF":   "1",
		},
		MCP:         gooseMCP,
		ContextFile: ".config/goose/.goosehints",
		Model:       gooseModel,
		Ask:         &AskAdapter{Env: []string{"GOOSE_MODE=approve"}},
		// The sessions, the logs and the secrets of Goose.
		StatePaths: []string{"~/.local/share/goose/sessions", "~/.local/state/goose", "~/.config/goose/secrets.yaml"},
		Resume:     gooseResume,
		UserConfig: gooseConfig,
		available:  true,
	},
	{
		Name:        "grok",
		Description: "Grok Build, the coding agent of xAI",
		Template:    officialRef("grok"),
		Command:     []string{"grok", "--always-approve"},
		Prompt:      []string{"grok", "--always-approve", "-p", PromptPlaceholder},
		Services:    []string{"xai", "github"},
		// The host of an API key. The hosts of a login with a Grok account
		// and the telemetry hosts are not in the rules.
		Rules: []string{"api.x.ai:443"},
		Env: map[string]string{
			"GROK_DISABLE_AUTOUPDATER": "1",
			"GROK_TELEMETRY_ENABLED":   "0",
			"DISABLE_TELEMETRY":        "1",
		},
		MCP:         grokMCP,
		ContextFile: ".grok/AGENTS.md",
		// The sessions and their database, the logs, the ID of the
		// installation and the login of Grok Build.
		StatePaths: []string{
			"~/.grok/sessions", "~/.grok/agent-host", "~/.grok/active_sessions.json", "~/.grok/logs",
			"~/.grok/memtrace", "~/.grok/agent_id", "~/.grok/auth.json",
		},
		PermissionFlags: []string{"--always-approve"},
		Resume:          grokResume,
		UserConfig:      grokConfig,
		available:       true,
	},
	{
		Name:        "pi",
		Description: "Pi, a small open-source coding agent",
		Template:    officialRef("pi"),
		// Pi has no permission prompts. --approve trusts the files of the
		// workspace, so that Pi does not ask about a project with a .pi
		// folder.
		Command: []string{"pi", "--approve"},
		Prompt:  []string{"pi", "--approve", "-p", PromptPlaceholder},
		// The model providers that Pi reads from the environment, and
		// github for gh and Git.
		Services: []string{"anthropic", "openai", "google", "aws", "openrouter", "groq", "mistral", "xai", "github"},
		// The model catalogue (pi.dev) and the API hosts of the model
		// providers. As for claude, the Bedrock hosts come from the policy
		// presets.
		Rules: []string{
			"pi.dev:443",
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
		},
		Env:         map[string]string{"PI_SKIP_VERSION_CHECK": "1"},
		MCP:         piMCP,
		ContextFile: ".pi/agent/AGENTS.md",
		Model:       piModel,
		Ask:         &AskAdapter{None: true},
		// The sessions, the login of the user and the logins and the log of
		// the MCP servers.
		StatePaths:      []string{"~/.pi/agent/sessions", "~/.pi/agent/auth.json", "~/.pi/agent/mcp-auth.json", "~/.pi/agent/mcp.log"},
		PermissionFlags: []string{"--approve"},
		Resume:          piResume,
		UserConfig:      piConfig,
		available:       true,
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
	a.KeyOnly = slices.Clone(a.KeyOnly)
	a.Rules = slices.Clone(a.Rules)
	a.Env = maps.Clone(a.Env)
	a.StatePaths = slices.Clone(a.StatePaths)
	a.Prompt = slices.Clone(a.Prompt)
	a.PermissionFlags = slices.Clone(a.PermissionFlags)
	a.PromptPermissionFlags = slices.Clone(a.PromptPermissionFlags)
	if a.OAuth != nil {
		o := *a.OAuth
		a.OAuth = &o
	}
	if a.MCP != nil {
		mc := *a.MCP
		a.MCP = &mc
	}
	a.Ask = a.Ask.clone()
	a.Model = a.Model.clone()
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
