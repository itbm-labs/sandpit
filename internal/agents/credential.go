package agents

import "slices"

// Credential tells how an agent logs in to its model provider. The CLI
// examines it before it makes a sandbox: an agent with no credential shows a
// login page in the sandbox, or stops.
type Credential struct {
	// Services are the credential services of which the agent needs one.
	// They are in Agent.Services.
	Services []string
	// Env are the variables with which the user gives the agent a login or
	// another provider, for example Amazon Bedrock. The variables of the
	// services are not in it.
	Env []string
	// KeyName is the name of the secret value of the services, for example
	// "an API key".
	KeyName string
	// LoginNote is a condition of the OAuth login, or empty.
	LoginNote string
	// KeyFirst is true when most users of the service have an API key and
	// not an OAuth login.
	KeyFirst bool
}

// googleLoginNote is the condition of an OAuth login of the google service.
// Since 18 June 2026, Gemini CLI works only with these licences and with paid
// API keys, and not with the individual plans of Google:
// https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/
const googleLoginNote = "it needs a Gemini Code Assist Standard or Enterprise licence"

// modelProviders is the credential of an agent that works with each model
// provider. Such an agent has no OAuth adapter, so it needs an API key.
var modelProviders = &Credential{Services: []string{"anthropic", "openai", "google", "openrouter", "groq", "mistral", "xai", "aws"}}

// agentCredentials are the credentials of the built-in adapters, by name.
var agentCredentials = map[string]*Credential{
	"claude": {
		Services: []string{"anthropic"},
		Env: []string{
			"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_BASE_URL",
			"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
		},
	},
	"codex": {
		Services: []string{"openai"},
		Env:      []string{"CODEX_API_KEY", "OPENAI_BASE_URL"},
	},
	"gemini": {
		Services:  []string{"google"},
		Env:       []string{"GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_GCA", "GOOGLE_GEMINI_BASE_URL"},
		KeyName:   "a paid API key",
		LoginNote: googleLoginNote,
		KeyFirst:  true,
	},
	"copilot": {
		Services: []string{"copilot"},
		KeyName:  `a fine-grained GitHub token with the "Copilot Requests" permission`,
		// Copilot CLI also reads the variables of the github service.
		Env: []string{"GH_TOKEN", "GITHUB_TOKEN"},
	},
	"kiro":         {Services: []string{"kiro"}},
	"opencode":     modelProviders,
	"docker-agent": modelProviders,
	"goose":        modelProviders,
	"pi":           modelProviders,
	"antigravity":  {Services: []string{"google"}, KeyFirst: true},
	"cursor":       {Services: []string{"cursor"}},
	"droid":        {Services: []string{"factory"}},
	"grok":         {Services: []string{"xai"}},
}

// Credential returns how the agent logs in. ok is false for an agent that
// needs no login, for example the shell.
func (a Agent) Credential() (c Credential, ok bool) {
	p := agentCredentials[a.Name]
	if p == nil {
		return Credential{}, false
	}
	c = *p
	c.Services = slices.Clone(p.Services)
	c.Env = slices.Clone(p.Env)
	if c.KeyName == "" {
		c.KeyName = "an API key"
	}
	return c, true
}

// LoginCredential returns the credential of the agent that uses the OAuth
// login of the service on the host. ok is false when no agent uses it.
func LoginCredential(service string) (c Credential, ok bool) {
	for _, a := range Builtin() {
		if a.UsesLogin(service) {
			return a.Credential()
		}
	}
	return Credential{}, false
}

// UsesLogin tells if the agent can use an OAuth login of the service on the
// host. Another agent can use only an API key of the service.
func (a Agent) UsesLogin(service string) bool {
	return a.OAuth != nil && a.OAuth.Service == service
}
