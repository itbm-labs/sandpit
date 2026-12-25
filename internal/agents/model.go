package agents

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/itbm-labs/sandpit/internal/modelserver"
)

// Model servers of the agents.
//
// A sandbox can use another model server than the model service of its
// agent: a server on the computer of the user, for example Ollama, or a
// server on the network (package modelserver). An agent that supports it has
// a model adapter (Agent.Model). The adapter tells the agent the URL, the
// key and the model: with environment variables, and with a configuration
// file for an agent that reads no variable for it. So each start of the
// agent in the sandbox uses the server: the agent session, a prompt command,
// and a command that the user types in a shell.
//
// The settings of each adapter come from the documentation of the agent.
// The e2e test TestModelServerAgents runs the agents with a fake server.

// The APIs that an agent can use on a model server.
const (
	// APIAnthropic is the messages API of Anthropic (/v1/messages).
	APIAnthropic = "anthropic"
	// APIOpenAIChat is the chat completions API of OpenAI
	// (/v1/chat/completions).
	APIOpenAIChat = "openai-chat"
	// APIOpenAIResponses is the responses API of OpenAI (/v1/responses).
	APIOpenAIResponses = "openai-responses"
)

// ModelProvider is the name of the model provider that Sandpit writes into
// the configuration file of an agent.
const ModelProvider = "sandpit"

// modelKeyVar is the guest variable with the key of the model server, for an
// agent whose configuration file names a variable.
const modelKeyVar = "SANDPIT_MODEL_KEY"

// ModelServer is the model server of a sandbox, as the agent sees it.
type ModelServer struct {
	// Name is the name of the model.
	Name string
	// URL is the base URL: with /v1 for an API of OpenAI, and with no /v1
	// for the API of Anthropic.
	URL string
	// Key is the key that the agent sends. It is a placeholder, or a fixed
	// text for a server with no key, because most agents do not start with
	// no key.
	Key string
	// Context is the context window in tokens, or 0 when it is not known.
	Context int
	// Local tells that the server is not on the internet.
	Local bool
}

// ContextText returns the context window as a text, or "" when it is not
// known.
func (s ModelServer) ContextText() string {
	if s.Context <= 0 {
		return ""
	}
	return strconv.Itoa(s.Context)
}

// ModelSettings are the settings of an agent for a model server.
type ModelSettings struct {
	// Env is added to the environment of the sandbox.
	Env map[string]string
	// Files are merged into the configuration files of the agent. The
	// settings of the model win over the settings in the files.
	Files []GuestFile
	// Keys are written into the root table of a TOML file.
	Keys []GuestTOMLKeys
}

// GuestTOMLKeys are keys of the root table of a TOML file (see
// guestproto.TOMLKeys).
type GuestTOMLKeys struct {
	// Path is relative to the home folder of the agent user.
	Path string
	// Set holds the keys. Each value is a string, a number or a boolean.
	Set map[string]json.RawMessage
}

// ModelAdapter tells an agent about a model server.
type ModelAdapter struct {
	// API is the API that the agent uses.
	API string
	// Settings makes the settings of the agent.
	Settings func(ModelServer) ModelSettings
	// StatePaths are the configuration files that hold the settings. A
	// template save of a sandbox with a model server leaves them out, so
	// that a sandbox with the template does not use the server.
	StatePaths []string
}

// ModelSettings returns the settings of the agent for a model server. ok is
// false when the agent cannot use a model server.
func (a Agent) ModelSettings(s ModelServer) (ModelSettings, bool) {
	if a.Model == nil || a.Model.Settings == nil {
		return ModelSettings{}, false
	}
	return a.Model.Settings(s), true
}

// CanUse tells if the agent can use a model server of the provider: the agent
// has a model adapter, and the server has the API of the adapter.
func (a Agent) CanUse(p modelserver.Provider) bool {
	if a.Model == nil {
		return false
	}
	if a.Model.API == APIAnthropic {
		return p.Anthropic
	}
	return p.OpenAI
}

// ModelProviders returns the names of the providers that the agent can use
// (see CanUse), or nil.
func (a Agent) ModelProviders() []string {
	var out []string
	for _, name := range modelserver.Names() {
		if p, ok := modelserver.Lookup(name); ok && a.CanUse(p) {
			out = append(out, name)
		}
	}
	return out
}

// modelServices are the credential services of model providers. A sandbox
// with a model server does not get them. The services that also have another
// use, for example aws and github, are not in the list.
var modelServices = []string{"anthropic", "copilot", "google", "groq", "mistral", "openai", "openrouter", "xai"}

// IsModelService tells if the credential service is for a model provider
// only.
func IsModelService(name string) bool { return slices.Contains(modelServices, name) }

// sharedRules are the rules of the built-in agents that are not only for a
// model provider: Copilot CLI and gh use the same host.
var sharedRules = []string{"api.github.com:443"}

// WithModelServer returns a copy of a for a sandbox with a model server: with
// no credential services and no network rules of the model providers, and
// with the state paths of the model adapter. The rules of the built-in
// agents are the hosts of model providers and of logins.
func (a Agent) WithModelServer() Agent {
	a = a.clone()
	a.Services = slices.DeleteFunc(a.Services, IsModelService)
	a.KeyOnly = slices.DeleteFunc(a.KeyOnly, IsModelService)
	a.Rules = slices.DeleteFunc(a.Rules, func(rule string) bool {
		return !slices.Contains(sharedRules, rule) && slices.ContainsFunc(builtins, func(b Agent) bool { return slices.Contains(b.Rules, rule) })
	})
	if a.Model != nil {
		a.StatePaths = append(a.StatePaths, a.Model.StatePaths...)
	}
	return a
}

// EnvModel makes the model adapter of an agent that reads the settings from
// environment variables. env makes the variables.
func EnvModel(api string, env func(ModelServer) map[string]string) *ModelAdapter {
	return &ModelAdapter{API: api, Settings: func(s ModelServer) ModelSettings {
		return ModelSettings{Env: env(s)}
	}}
}

// The model adapters of the built-in agents.
var (
	// claudeModel: ANTHROPIC_AUTH_TOKEN goes into the header Authorization,
	// and Claude Code then uses no login. Claude Code asks for its small
	// model for background work, and a subagent can ask for each model
	// class, so all classes get the model. The attribution header changes
	// with each request, and so it stops the prompt cache of a local server.
	// For a model name that it does not know, Claude Code expects a context
	// window of one million tokens and does not compact the conversation in
	// time, so it gets the window.
	claudeModel = EnvModel(APIAnthropic, func(s ModelServer) map[string]string {
		env := map[string]string{
			"ANTHROPIC_BASE_URL":                     s.URL,
			"ANTHROPIC_AUTH_TOKEN":                   s.Key,
			"ANTHROPIC_MODEL":                        s.Name,
			"ANTHROPIC_DEFAULT_FABLE_MODEL":          s.Name,
			"ANTHROPIC_DEFAULT_OPUS_MODEL":           s.Name,
			"ANTHROPIC_DEFAULT_SONNET_MODEL":         s.Name,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL":          s.Name,
			"CLAUDE_CODE_SUBAGENT_MODEL":             s.Name,
			"CLAUDE_CODE_ATTRIBUTION_HEADER":         "0",
			"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS": "1",
		}
		if s.Context > 0 {
			env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] = s.ContextText()
		}
		return env
	})
	// codexModel: Codex reads the model and the provider only from its
	// configuration file, and only the responses API. The web search tool
	// runs on the servers of OpenAI, so another server cannot run it.
	codexModel = &ModelAdapter{
		API: APIOpenAIResponses,
		Settings: func(s ModelServer) ModelSettings {
			keys := map[string]json.RawMessage{
				"model":          rawJSON(s.Name),
				"model_provider": rawJSON(ModelProvider),
				"web_search":     rawJSON("disabled"),
			}
			if s.Context > 0 {
				keys["model_context_window"] = rawJSON(s.Context)
			}
			return ModelSettings{
				Env: map[string]string{modelKeyVar: s.Key},
				Files: []GuestFile{{
					Path: ".codex/config.toml",
					Merge: map[string]json.RawMessage{ModelProvider: rawJSON(map[string]any{
						"name": "Sandpit", "base_url": s.URL, "wire_api": "responses", "env_key": modelKeyVar,
					})},
					Mode:   0o600,
					Format: "toml-table",
					Under:  "model_providers",
				}},
				Keys: []GuestTOMLKeys{{Path: ".codex/config.toml", Set: keys}},
			}
		},
		StatePaths: []string{"~/.codex/config.toml"},
	}
	// copilotModel: COPILOT_OFFLINE stops the requests to GitHub, so that
	// Copilot CLI needs no login for a local server.
	copilotModel = EnvModel(APIOpenAIChat, func(s ModelServer) map[string]string {
		env := map[string]string{
			"COPILOT_PROVIDER_TYPE":     "openai",
			"COPILOT_PROVIDER_BASE_URL": s.URL,
			"COPILOT_PROVIDER_API_KEY":  s.Key,
			"COPILOT_MODEL":             s.Name,
		}
		if s.Local {
			env["COPILOT_OFFLINE"] = "true"
		}
		return env
	})
	// opencodeModel: OPENCODE_CONFIG_CONTENT wins over the configuration
	// files of the user and of the project. OpenCode then needs no model
	// catalogue.
	opencodeModel = EnvModel(APIOpenAIChat, func(s ModelServer) map[string]string {
		model := map[string]any{"name": s.Name}
		if s.Context > 0 {
			model["limit"] = map[string]any{"context": s.Context, "output": outputTokens(s.Context)}
		}
		return map[string]string{
			modelKeyVar: s.Key,
			"OPENCODE_CONFIG_CONTENT": string(rawJSON(map[string]any{
				"model":       ModelProvider + "/" + s.Name,
				"small_model": ModelProvider + "/" + s.Name,
				"provider": map[string]any{ModelProvider: map[string]any{
					"npm":     "@ai-sdk/openai-compatible",
					"name":    "Sandpit",
					"options": map[string]any{"baseURL": s.URL, "apiKey": "{env:" + modelKeyVar + "}"},
					"models":  map[string]any{s.Name: model},
				}},
			})),
			"OPENCODE_DISABLE_MODELS_FETCH": "1",
		}
	})
	// gooseModel: the provider openai of Goose accepts each server with the
	// chat completions API. OPENAI_BASE_URL has the /v1.
	gooseModel = EnvModel(APIOpenAIChat, func(s ModelServer) map[string]string {
		env := map[string]string{
			"GOOSE_PROVIDER":  "openai",
			"GOOSE_MODEL":     s.Name,
			"OPENAI_BASE_URL": s.URL,
			"OPENAI_API_KEY":  s.Key,
		}
		if s.Context > 0 {
			env["GOOSE_CONTEXT_LIMIT"] = s.ContextText()
		}
		return env
	})
	// piModel: Pi reads its providers from models.json, and the default
	// model from settings.json.
	piModel = &ModelAdapter{
		API: APIOpenAIChat,
		Settings: func(s ModelServer) ModelSettings {
			model := map[string]any{"id": s.Name}
			if s.Context > 0 {
				model["contextWindow"] = s.Context
				model["maxTokens"] = outputTokens(s.Context)
			}
			return ModelSettings{
				Env: map[string]string{modelKeyVar: s.Key},
				Files: []GuestFile{
					{
						Path: ".pi/agent/models.json",
						Merge: map[string]json.RawMessage{ModelProvider: rawJSON(map[string]any{
							"name": "Sandpit", "baseUrl": s.URL, "api": "openai-completions", "apiKey": "$" + modelKeyVar,
							"models": []any{model},
						})},
						Mode: 0o600, Format: "json", Under: "providers",
					},
					{
						Path:  ".pi/agent/settings.json",
						Merge: map[string]json.RawMessage{"defaultProvider": rawJSON(ModelProvider), "defaultModel": rawJSON(s.Name)},
						Mode:  0o600,
					},
				},
			}
		},
		StatePaths: []string{"~/.pi/agent/models.json", "~/.pi/agent/settings.json"},
	}
)

// outputTokens returns the number of tokens for an answer in a context
// window: a quarter of the window, and at most 32000.
func outputTokens(window int) int { return min(window/4, 32000) }

// clone returns a deep copy of m. The function is the same.
func (m *ModelAdapter) clone() *ModelAdapter {
	if m == nil {
		return nil
	}
	c := *m
	c.StatePaths = slices.Clone(m.StatePaths)
	return &c
}
