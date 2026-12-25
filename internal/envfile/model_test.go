package envfile

import (
	"context"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// modelFile is a file with one entry web with the lines, each with the
// indentation of a key of the entry.
func modelFile(lines ...string) string {
	return "version: 1\nsandboxes:\n  web:\n    agent: claude\n    name: web-dev\n    " + strings.Join(lines, "\n    ") + "\n"
}

func TestParseModel(t *testing.T) {
	f, err := parseText(t, modelFile("model: {provider: ollama, name: \"coder:30b\", base_url: \"http://localhost:1234\", context_window: 65536}", "ask: true"))
	if err != nil {
		t.Fatal(err)
	}
	s := f.Lookup("web")
	if m := s.Model; m == nil || *m != (ModelServer{Provider: "ollama", Name: "coder:30b", BaseURL: "http://localhost:1234", ContextWindow: 65536}) || s.Ask == nil || !*s.Ask {
		t.Fatalf("model %+v, ask %v", s.Model, s.Ask)
	}
	for _, lines := range []string{"model: null", "ask: null", "model:\n    ask:"} {
		f, err := parseText(t, modelFile(lines))
		if err != nil {
			t.Fatalf("%s: %v", lines, err)
		}
		if s := f.Lookup("web"); s.Model != nil || s.Ask != nil {
			t.Errorf("%s: model %+v, ask %v", lines, s.Model, s.Ask)
		}
	}
	for _, tc := range []struct{ line, want string }{
		{"model: {provider: none}", ""},
		{"model: {provider: vllm}", ""},
		{"model: {provider: openai-compatible, base_url: \"https://models.example.com/v1\"}", ""},
		{"model: ollama", "sandboxes.web.model: must be a mapping"},
		{"model: {}", "sandboxes.web.model.provider: the model needs a provider"},
		{"model: {name: coder}", "sandboxes.web.model.provider: the model needs a provider"},
		{"model: {provider: other}", `unknown provider "other"; use ollama, lmstudio`},
		{"model: {provider: none, name: coder}", "it has no other key"},
		{"model: {provider: ollama, url: x}", `sandboxes.web.model: unknown key "url"`},
		{"model: {provider: ollama, name: \"a b\"}", "sandboxes.web.model.name"},
		{"model: {provider: ollama, context_window: 12}", "sandboxes.web.model.context_window"},
		{"model: {provider: ollama, context_window: many}", "must be a whole number"},
		{"model: {provider: ollama, base_url: \"ftp://a\"}", "sandboxes.web.model.base_url"},
		{"model: {provider: openai-compatible, name: coder}", "sandboxes.web.model.base_url"},
		{"ask: often", "sandboxes.web.ask: must be true or false"},
	} {
		_, err := parseText(t, modelFile(tc.line))
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: error %v, want %q", tc.line, err, tc.want)
		}
	}
}

// A file with no model and no ask keeps its digest, so the user does not
// need to accept it again after an update of Sandpit.
func TestModelDigest(t *testing.T) {
	digest := func(lines ...string) string {
		t.Helper()
		f, err := parseText(t, modelFile(lines...))
		if err != nil {
			t.Fatal(err)
		}
		return f.Digest()
	}
	plain := digest("mode: direct")
	if digest("mode: direct", "model:", "ask:") != plain {
		t.Error("empty keys changed the digest")
	}
	seen := map[string]string{plain: "plain"}
	for _, l := range []string{"model: {provider: ollama}", "model: {provider: ollama, name: coder}", "ask: true", "ask: false"} {
		d := digest("mode: direct", l)
		if seen[d] != "" {
			t.Errorf("%s has the digest of %s", l, seen[d])
		}
		seen[d] = l
	}
}

func TestPlanModel(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, `version: 1
sandboxes:
  local: {agent: claude, name: local, model: {provider: ollama, name: coder}, ask: true}
  remote: {agent: claude, name: remote, model: {provider: openrouter, name: acme/coder, context_window: 8192}, ask: false}
  own: {agent: claude, name: own, model: {provider: none}}
  plain: {agent: claude, name: plain}
`)
	p := e.plan(t, f)
	for key, want := range map[string]struct {
		model     *api.ModelServer
		ask       *bool
		sensitive []string
	}{
		"local":  {&api.ModelServer{Provider: ptr("ollama"), Name: ptr("coder")}, ptr(true), []string{`the code of the agent to the model "coder" on Ollama at "http://localhost:11434"`}},
		"remote": {&api.ModelServer{Provider: ptr("openrouter"), Name: ptr("acme/coder"), ContextWindow: ptr(8192)}, ptr(false), []string{`to the model "acme/coder" on OpenRouter at "https://openrouter.ai`, "no permission prompts"}},
		"own":    {&api.ModelServer{Provider: ptr("none")}, nil, []string{"to the model service of the agent, also when your setting agent_models"}},
		"plain":  {},
	} {
		it := p.Item(key)
		if got := modelTextOrNone(it.Request.Model); got != modelTextOrNone(want.model) {
			t.Errorf("%s: request %s", key, got)
		}
		if a := it.Request.Ask; (a == nil) != (want.ask == nil) || a != nil && *a != *want.ask {
			t.Errorf("%s: request ask %v", key, a)
		}
		if len(it.Sensitive) != len(want.sensitive) {
			t.Errorf("%s: sensitive %q", key, it.Sensitive)
		}
		var marked []string
		for _, c := range it.Changes() {
			if c.Sensitive {
				marked = append(marked, c.Text)
			}
		}
		for _, x := range want.sensitive {
			if !hasText(it.Sensitive, x) || !hasText(marked, x) {
				t.Errorf("%s: sensitive %q, changes %q, want %q", key, it.Sensitive, marked, x)
			}
		}
	}
}

func modelTextOrNone(m *api.ModelServer) string {
	if m == nil {
		return "nothing"
	}
	return modelText(m)
}

func TestDriftModel(t *testing.T) {
	have := &api.ModelServer{Provider: ptr("ollama"), Name: ptr("coder:latest"), BaseUrl: ptr("http://localhost:11434"), ContextWindow: ptr(8192)}
	for _, tc := range []struct {
		line  string
		model *api.ModelServer
		ask   *bool
		want  string
	}{
		{"mode: direct", have, ptr(true), ""},
		{"model: {provider: ollama}", have, nil, ""},
		{"model: {provider: ollama, name: coder, base_url: \"http://127.0.0.1:11434/v1\", context_window: 8192}", have, nil, ""},
		{"model: {provider: none}", nil, nil, ""},
		{"ask: false", nil, nil, ""},
		{"model: {provider: none}", have, nil, "model none | ollama coder:latest at http://localhost:11434 with 8192 tokens"},
		{"model: {provider: ollama, name: coder}", nil, nil, "model ollama coder | none"},
		{"model: {provider: vllm}", have, nil, "model vllm | ollama coder:latest at http://localhost:11434 with 8192 tokens"},
		{"model: {provider: ollama, name: \"coder:30b\"}", have, nil, "model ollama coder:30b | ollama coder:latest at http://localhost:11434 with 8192 tokens"},
		{"model: {provider: ollama, base_url: \"http://localhost:1\"}", have, nil, "model ollama at http://localhost:1 | ollama coder:latest at http://localhost:11434 with 8192 tokens"},
		{"model: {provider: ollama, context_window: 4096}", have, nil, "model ollama with 4096 tokens | ollama coder:latest at http://localhost:11434 with 8192 tokens"},
		{"ask: true", nil, nil, "ask true | false"},
		{"ask: false", nil, ptr(true), "ask false | true"},
	} {
		e := newTestEnv(t)
		f := e.load(t, modelFile(tc.line))
		e.srv.AddSandbox(api.Sandbox{Name: "web-dev", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct, Labels: labels(f, "web"), Model: tc.model, Ask: tc.ask})
		var got []string
		for _, d := range e.plan(t, f).Item("web").Drift {
			if d.Field == "model" || d.Field == "ask" {
				got = append(got, d.Field+" "+d.File+" | "+d.Sandbox)
			}
		}
		if strings.Join(got, "; ") != tc.want {
			t.Errorf("%s: drift %q, want %q", tc.line, got, tc.want)
		}
	}
}

// Apply does not remove a sandbox to make it again when the create cannot
// work.
func TestApplyRecreateModel(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		old        bool
		models     map[string][]api.ModelInfo
		want       string
	}{
		{"no server", "model: {provider: ollama, name: coder}", false, nil, "does not answer"},
		{"no model", "model: {provider: ollama, name: coder}", false, map[string][]api.ModelInfo{"ollama": {{Name: "other"}}}, "does not have the model coder"},
		{"older daemon", "model: {provider: ollama, name: coder}", true, nil, "older than this command"},
		{"older daemon, ask", "ask: true", true, nil, "older than this command"},
		{"model", "model: {provider: ollama, name: coder}", false, map[string][]api.ModelInfo{"ollama": {{Name: "coder"}}}, ""},
		{"older daemon, no model", "mode: direct", true, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			f := e.load(t, modelFile(tc.line, "template: t:2"))
			e.srv.AddSandbox(api.Sandbox{Name: "web-dev", Agent: "claude", Workspace: ptr(e.dir), Labels: labels(f, "web"), Template: api.TemplateRef{Ref: "t:1"}})
			e.srv.Models, e.srv.NoModels = tc.models, tc.old
			_, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Recreate: true, Yes: true})
			removed := len(e.srv.RequestsTo("DELETE", "/v1/sandboxes/web-dev"))
			if tc.want == "" {
				if err != nil || removed != 1 {
					t.Fatalf("Apply: %v, %d removals", err, removed)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || removed != 0 {
				t.Fatalf("Apply: %v, %d removals", err, removed)
			}
		})
	}
	// The create of a new sandbox tells it too.
	e := newTestEnv(t)
	e.srv.NoModels = true
	f := e.load(t, modelFile("ask: true"))
	if _, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{}); err == nil || !strings.Contains(err.Error(), "older than this command") {
		t.Fatalf("Apply: %v", err)
	}
}
