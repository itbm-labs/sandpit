package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestAgentModelKeys(t *testing.T) {
	var many strings.Builder
	for i := range MaxAgentSettings + 1 {
		fmt.Fprintf(&many, "  a%d: true\n", i)
	}
	model := func(agent string, want AgentModel, wantExact bool) func(Settings) bool {
		return func(s Settings) bool {
			m, exact, ok := s.ModelFor(agent)
			return ok == (want != AgentModel{}) && m == want && exact == wantExact
		}
	}
	runKeyCases(t, []keyCase{
		{"no key", "docker: true\n", model("claude", AgentModel{}, false), ""},
		{"all keys", "agent_models:\n  claude:\n    provider: ollama\n    name: coder:30b\n    base_url: http://localhost:11435\n    context_window: 65536\n",
			model("claude", AgentModel{Provider: "ollama", Name: "coder:30b", BaseURL: "http://localhost:11435", ContextWindow: 65536}, true), ""},
		{"provider only", "agent_models:\n  claude: {provider: lmstudio}\n", model("claude", AgentModel{Provider: "lmstudio"}, true), ""},
		{"all agents", "agent_models:\n  \"*\": {provider: vllm}\n", model("codex", AgentModel{Provider: "vllm"}, false), ""},
		{"other agent", "agent_models:\n  claude: {provider: vllm}\n", model("codex", AgentModel{}, false), ""},
		{"own service", "agent_models:\n  \"*\": {provider: vllm}\n  codex: {provider: none}\n", model("codex", AgentModel{}, true), ""},
		{"bad agent", "agent_models:\n  Claude Code: {provider: ollama}\n", nil, `agent_models: "Claude Code" is not the name of an agent; use a name from sandpit agent ls, or "*"`},
		{"no provider", "agent_models:\n  claude: {name: coder}\n", nil, `agent_models["claude"].provider: "" is not a provider; use one of [ollama lmstudio llamacpp vllm`},
		{"bad provider", "agent_models:\n  claude: {provider: olama}\n", nil, `agent_models["claude"].provider: "olama" is not a provider`},
		{"none with a name", "agent_models:\n  claude: {provider: none, name: coder}\n", nil, `agent_models["claude"].provider is none, so the entry must have no other key`},
		{"bad name", "agent_models:\n  claude: {provider: ollama, name: a b}\n", nil, `agent_models["claude"].name: the model name can have only printable ASCII`},
		{"bad window", "agent_models:\n  claude: {provider: ollama, context_window: 10}\n", nil, `agent_models["claude"].context_window: the context window must have`},
		{"no URL", "agent_models:\n  codex: {provider: openai-compatible, name: a}\n", nil, `agent_models["codex"].base_url: the provider needs a base URL`},
		{"URL with a password", "agent_models:\n  codex: {provider: openai-compatible, name: a, base_url: \"https://me:hidden@models.example.com\"}\n", nil, `agent_models["codex"].base_url: the base URL must not have a user name or a password`},
		{"ask", "agent_ask:\n  claude: true\n", func(s Settings) bool {
			ask, exact := s.AskFor("claude")
			other, otherExact := s.AskFor("codex")
			return ask && exact && !other && !otherExact
		}, ""},
		{"ask of all agents", "agent_ask:\n  claude: false\n  \"*\": true\n", func(s Settings) bool {
			ask, exact := s.AskFor("claude")
			other, otherExact := s.AskFor("codex")
			return !ask && exact && other && !otherExact
		}, ""},
		{"ask with a bad agent", "agent_ask:\n  \"\": true\n", nil, `agent_ask: "" is not the name of an agent`},
		{"ask with too many agents", "agent_ask:\n" + many.String(), nil, "agent_models and agent_ask can have 64 entries at most, not 65"},
	})
}

// TestAgentModelErrorHidesPassword checks that an error never shows the
// password of a base URL.
func TestAgentModelErrorHidesPassword(t *testing.T) {
	s := Defaults()
	s.AgentModels = map[string]AgentModel{"codex": {Provider: "ollama", BaseURL: "http://me:hidden@localhost:1"}}
	if err := s.Validate(); err == nil || strings.Contains(err.Error(), "hidden") {
		t.Errorf("Validate() = %v", err)
	}
}
