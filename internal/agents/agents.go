// Package agents holds the agent adapters: the template, the start command,
// the credential services and the default network rules of each agent.
//
// Phase 1 has Claude Code ("claude"), Codex ("codex") and Gemini CLI
// ("gemini"), and a plain "shell". Phase 2 adds GitHub Copilot CLI
// ("copilot"), OpenCode ("opencode") and Kiro CLI ("kiro"). Another agent
// runs with the shell adapter and a template that sets the command label,
// for example "sandpit run shell --template my-agent:1". A template can
// override the values with OCI labels (see package templates).
//
// The Dockerfile of each official template is in the folder templates/ of
// the repository. Its labels have the same command, services and rules as
// the adapter, and its env label is a subset of the adapter environment.
// A test checks this.
//
// Each built-in adapter has a phase and an availability flag. Available
// tells if this version of Sandpit supports the adapter. Phase is data for
// the documentation and the API: it tells when an adapter that is not
// available comes. Use Available, not Phase, to decide if a sandbox can use
// an adapter.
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
	// Rules are host patterns that the sandbox allows by default (template
	// rules).
	Rules []string `json:"rules"`
	// Env is added to the agent environment.
	Env map[string]string `json:"env,omitempty"`
	// Phase is the roadmap phase that supports the agent.
	Phase int `json:"phase"`

	// available is true when this version of Sandpit supports the agent.
	// Only the built-in table sets it.
	available bool
}

// Available tells if this version of Sandpit supports the agent. A
// sandbox cannot use an agent that is not available: Phase tells when it
// comes. An Agent that a caller makes is not available.
func (a Agent) Available() bool { return a.available }

// Builtin returns all built-in adapters, sorted by name. It includes the
// adapters that are not available yet (see Agent.Available).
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
