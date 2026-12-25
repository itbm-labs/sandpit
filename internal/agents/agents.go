// Package agents holds the agent adapters: the template, the start command,
// the credential services and the default network rules of each agent.
//
// Phase 1 has Claude Code ("claude"), Codex ("codex") and Gemini CLI
// ("gemini"), and a plain "shell". Phase 2 adds GitHub Copilot CLI
// ("copilot"), OpenCode ("opencode") and Kiro CLI ("kiro"). Docker Agent
// ("docker-agent"), the Antigravity CLI ("antigravity"), Cursor CLI
// ("cursor"), Factory Droid ("droid"), Goose ("goose"), Grok Build ("grok")
// and Pi ("pi") also have an adapter. A template can override the values
// with OCI labels (see package templates).
//
// Another agent has an agent file (package agentdef): one YAML file of the
// user gives the values of the adapter, or changes the values of a built-in
// one. New makes such an adapter. Without a file, another agent runs with
// the shell adapter and a template that sets the command label, for example
// "sandpit run shell --template my-agent:1".
//
// The Dockerfile of each official template is in the folder templates/ of
// the repository. Its labels have the same command, services and rules as
// the adapter, and its env label is a subset of the adapter environment.
// A test checks this.
//
// Claude Code, Codex and Gemini CLI have an OAuth adapter (OAuth): the
// agent can sign in with an account, and the daemon keeps the real tokens
// on the host. The adapter makes the credential files of the agent from the
// placeholder tokens of a sandbox (AgentFiles). The rules of such an agent
// have each authorize, token and API host of its OAuth provider, so that a
// login in the sandbox works with the default policy.
//
// An adapter can have a prompt command (Prompt): the command that runs the
// agent for one prompt, with no terminal and with no question to the user.
// The tool agent_run of "sandpit mcp serve" uses it. The shell adapter has
// none.
//
// Each built-in adapter has a phase and an availability flag. Available
// tells if this version of Sandpit supports the adapter. Phase is data for
// the documentation and the API: it tells which phase of the Sandpit plan
// added the adapter. Use Available, not Phase, to decide if a sandbox can
// use an adapter. A sandbox with an adapter that is not available gets the
// error "The <name> agent is not available in this version of Sandpit."
// (code not_implemented).
package agents

// Agent is an agent adapter.
type Agent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Template is the default template reference.
	Template string `json:"template"`
	// Command is the start command in the guest.
	Command []string `json:"command"`
	// Services are the credential services whose placeholders the agent
	// gets.
	Services []string `json:"services"`
	// KeyOnly are the services of Services whose OAuth login the agent
	// cannot use, because the login belongs to another program. The
	// sandbox gets only an API key of such a service, and the gateway does
	// not change the login of the agent itself (see
	// credentials.Sandbox.SetKeyOnly). The template labels do not change
	// it.
	KeyOnly []string `json:"key_only,omitempty"`
	// Rules are host patterns that the sandbox allows by default (template
	// rules).
	Rules []string `json:"rules"`
	// Env is added to the agent environment.
	Env map[string]string `json:"env,omitempty"`
	// Phase is the phase of the Sandpit plan that added the agent.
	Phase int `json:"phase"`
	// StatePaths are the guest paths of the agent state, for example the
	// session history and the credential files. A template save leaves
	// them out of the template. A path is absolute, or it starts with
	// "~/", which is the home folder of the agent user. The template
	// labels do not change them.
	StatePaths []string `json:"state_paths,omitempty"`
	// OAuth is the OAuth adapter, or nil when the agent has no
	// subscription login that Sandpit supports. The template labels do
	// not change it. See AgentFiles.
	OAuth *OAuth `json:"-"`
	// MCP is the MCP adapter, or nil when the agent reads no MCP
	// configuration file that Sandpit can write. The template labels do
	// not change it. See MCPFiles.
	MCP *MCPAdapter `json:"-"`
	// Prompt is the command that runs the agent for one prompt, with no
	// terminal and with no question to the user, or nil when the agent
	// has no such mode. Exactly one item is PromptPlaceholder. The tool
	// agent_run of "sandpit mcp serve" uses it. The template labels do not
	// change it. See PromptArgv.
	Prompt []string `json:"prompt,omitempty"`

	// PermissionFlags are the flags in Command and in Prompt that let the
	// agent work with no question to the user. An agent file can replace
	// them. Nil means that the agent has no such flags.
	PermissionFlags []string `json:"permission_flags,omitempty"`
	// PromptPermissionFlags are the flags in Prompt, when they are not the
	// same as PermissionFlags.
	PromptPermissionFlags []string `json:"prompt_permission_flags,omitempty"`
	// Ask tells how the start command keeps the permission prompts of the
	// agent, or nil. See WithAsk.
	Ask *AskAdapter `json:"-"`
	// Model is the model adapter, or nil when the agent cannot use another
	// model server. See ModelSettings.
	Model *ModelAdapter `json:"-"`

	// available is true when this version of Sandpit supports the agent.
	// Only the built-in table and New set it.
	available bool
}

// Available tells if this version of Sandpit supports the agent. A
// sandbox cannot use an agent that is not available. An Agent that a
// caller makes without New is not available.
func (a Agent) Available() bool { return a.available }

// Builtin returns all built-in adapters, sorted by name. It includes the
// adapters that this version of Sandpit does not support (see
// Agent.Available).
func Builtin() []Agent { return builtin() }

// Lookup returns a built-in adapter.
func Lookup(name string) (Agent, bool) { return lookup(name) }

// WithLabels returns a copy of a with the values from template labels that
// are set and valid.
//
// Each label value is JSON (see package templates). The command, services
// and rules labels replace the values of a. The env label adds to Env, and
// a label value wins over a value of a. An invalid label has no effect.
// The name label does not change a: the caller selects the adapter.
func (a Agent) WithLabels(labels map[string]string) Agent { return withLabels(a, labels) }
