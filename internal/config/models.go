package config

import (
	"fmt"
	"maps"
	"slices"

	"github.com/itbm-labs/sandpit/internal/modelserver"
)

// AnyAgent is the key of agent_models and agent_ask for each agent that has
// no entry of its own.
const AnyAgent = "*"

// MaxAgentSettings is the largest number of entries of agent_models and of
// agent_ask.
const MaxAgentSettings = 64

// AgentModel is a model server for the new sandboxes of an agent. The create
// request can change each value.
type AgentModel struct {
	// Provider is the name of a provider: ollama, lmstudio, llamacpp, vllm,
	// openai-compatible, anthropic-compatible or openrouter. "none" means
	// the model service of the agent, for an agent that must not get the
	// server of the entry "*".
	Provider string `yaml:"provider" json:"provider"`
	// Name is the name of the model on the server. Empty means the only
	// model of the server.
	Name string `yaml:"name,omitempty" json:"name,omitempty"`
	// BaseURL is the URL of the server, as a program on the host uses it.
	// Empty means the usual address of the provider.
	BaseURL string `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	// ContextWindow is the context window of the model in tokens. 0 means
	// the value that the server tells.
	ContextWindow int `yaml:"context_window,omitempty" json:"context_window,omitempty"`
}

// ModelFor returns the model server of the settings for the agent. exact
// tells that the entry has the name of the agent and is not the entry "*".
// ok is false when the agent uses its own model service.
func (s Settings) ModelFor(agent string) (m AgentModel, exact, ok bool) {
	m, exact = s.AgentModels[agent]
	if !exact {
		m = s.AgentModels[AnyAgent]
	}
	if m.Provider == "" || m.Provider == modelserver.None {
		return AgentModel{}, exact, false
	}
	return m, exact, true
}

// AskFor returns the value of agent_ask for the agent. exact tells that the
// entry has the name of the agent and is not the entry "*".
func (s Settings) AskFor(agent string) (ask, exact bool) {
	if ask, exact = s.AgentAsk[agent]; exact {
		return ask, true
	}
	return s.AgentAsk[AnyAgent], false
}

// validateAgentModels checks agent_models and agent_ask. It does not tell if an
// agent exists, because the agents of the user come from other files.
func (s Settings) validateAgentModels() error {
	if n := max(len(s.AgentModels), len(s.AgentAsk)); n > MaxAgentSettings {
		return fmt.Errorf("agent_models and agent_ask can have %d entries at most, not %d", MaxAgentSettings, n)
	}
	for _, name := range slices.Sorted(maps.Keys(s.AgentModels)) {
		if !validAgentKey(name) {
			return fmt.Errorf("agent_models: %q is not the name of an agent; use a name from sandpit agent ls, or \"*\" for all agents", shortText(name))
		}
		if err := s.AgentModels[name].validate(); err != nil {
			return fmt.Errorf("agent_models[%q]%w", name, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.AgentAsk)) {
		if !validAgentKey(name) {
			return fmt.Errorf("agent_ask: %q is not the name of an agent; use a name from sandpit agent ls, or \"*\" for all agents", shortText(name))
		}
	}
	return nil
}

// validate checks the values of one entry. The text of the error starts with
// the key.
func (m AgentModel) validate() error {
	if m.Provider == modelserver.None {
		if m != (AgentModel{Provider: modelserver.None}) {
			return fmt.Errorf(".provider is %s, so the entry must have no other key", modelserver.None)
		}
		return nil
	}
	p, ok := modelserver.Lookup(m.Provider)
	if !ok {
		return fmt.Errorf(".provider: %q is not a provider; use one of %v or %s", shortText(m.Provider), modelserver.Names(), modelserver.None)
	}
	if m.Name != "" {
		if err := modelserver.CheckName(m.Name); err != nil {
			return fmt.Errorf(".name: %w", err)
		}
	}
	if err := modelserver.CheckContext(m.ContextWindow); err != nil {
		return fmt.Errorf(".context_window: %w", err)
	}
	if m.BaseURL == "" && len(p.URLs) > 0 {
		return nil
	}
	if _, err := modelserver.Parse(m.Provider, m.BaseURL); err != nil {
		return fmt.Errorf(".base_url: %w", err)
	}
	return nil
}

// validAgentKey tells if s is AnyAgent or can be the name of an agent: 1 to
// 32 lower case letters, digits and "-".
func validAgentKey(s string) bool {
	if s == AnyAgent {
		return true
	}
	if s == "" || len(s) > 32 {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}
