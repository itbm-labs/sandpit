package agentdef

import (
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/agents"
)

// Model tells an agent about a model server: the server of the option
// --provider in the place of the model service of the agent.
type Model struct {
	// API is the API that the agent uses: agents.APIAnthropic,
	// agents.APIOpenAIChat or agents.APIOpenAIResponses.
	API string `json:"api"`
	// Env are the variables for the agent. The texts {base_url}, {model},
	// {api_key} and {context_window} in a value get the values of the
	// server.
	Env map[string]string `json:"env"`
}

// The texts in a value of Model.Env that a value of the server replaces.
const (
	baseURLPlaceholder = "{base_url}"
	modelPlaceholder   = "{model}"
	apiKeyPlaceholder  = "{api_key}"
	contextPlaceholder = "{context_window}"
)

// modelAPIs are the values of model.api.
var modelAPIs = []string{agents.APIAnthropic, agents.APIOpenAIChat, agents.APIOpenAIResponses}

// adapter returns the model adapter of m. A variable that needs the context
// window is not there when the window is not known.
func (m *Model) adapter() *agents.ModelAdapter {
	env := maps.Clone(m.Env)
	return agents.EnvModel(m.API, func(s agents.ModelServer) map[string]string {
		r := strings.NewReplacer(baseURLPlaceholder, s.URL, modelPlaceholder, s.Name, apiKeyPlaceholder, s.Key,
			contextPlaceholder, s.ContextText())
		out := make(map[string]string, len(env))
		for k, v := range env {
			if s.Context > 0 || !strings.Contains(v, contextPlaceholder) {
				out[k] = r.Replace(v)
			}
		}
		return out
	})
}

func (d *decoder) model(n *yaml.Node, field string) (*Model, error) {
	m := &Model{}
	err := d.mapping(n, field, keys["model"], func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "api":
			m.API, err = d.text(v, sub)
		case "env":
			m.Env, err = d.texts(v, sub)
		}
		return err
	})
	return m, err
}

// validateModel checks the key model. The credential services of the model
// providers are not in a sandbox with a model server, so their variables can
// be in model.env.
func (d *decoder) validateModel(m *Model) {
	if m == nil {
		return
	}
	switch {
	case m.API == "":
		d.add("model", "needs api: the API that the agent uses; use one of %s", strings.Join(modelAPIs, ", "))
	case !slices.Contains(modelAPIs, m.API):
		d.add("model.api", "unknown API %s: use one of %s", quote(m.API), strings.Join(modelAPIs, ", "))
	}
	has := map[string]bool{}
	for _, k := range slices.Sorted(maps.Keys(m.Env)) {
		v := m.Env[k]
		field := "model.env." + k
		if !simpleKey.MatchString(k) {
			field = "model.env[" + quote(k) + "]"
		}
		switch {
		case !envPattern.MatchString(k):
			d.add(field, "bad variable name: use letters, digits and underscores, and do not start with a digit")
		case len(v) > maxEnvValue:
			d.add(field, "the value is longer than %d KiB", maxEnvValue>>10)
		case !utf8.ValidString(v) || strings.IndexByte(v, 0) >= 0:
			d.add(field, "the value has a NUL character")
		}
		for _, p := range []string{baseURLPlaceholder, modelPlaceholder} {
			has[p] = has[p] || strings.Contains(v, p)
		}
	}
	for _, p := range []string{baseURLPlaceholder, modelPlaceholder} {
		if !has[p] {
			d.add("model", "needs env with a variable that has %s in its value, because the agent must get it", p)
		}
	}
}
