package server

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestCreateModel(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	yes := true
	for _, c := range []struct {
		body  map[string]any
		model *sandbox.ModelRequest
		ask   *bool
	}{
		{map[string]any{"agent": "claude"}, nil, nil},
		{map[string]any{"agent": "claude", "ask": true, "model": map[string]any{"provider": "ollama", "name": "coder:30b", "base_url": "http://localhost:1", "context_window": 65536}},
			&sandbox.ModelRequest{Provider: "ollama", Name: "coder:30b", BaseURL: "http://localhost:1", Context: 65536}, &yes},
		{map[string]any{"agent": "claude", "model": map[string]any{"provider": "none"}}, &sandbox.ModelRequest{Provider: "none"}, nil},
	} {
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", c.body, nil)
		if got := mgr.lastReq; !reflect.DeepEqual(got.Model, c.model) || !reflect.DeepEqual(got.Ask, c.ask) {
			t.Errorf("%v: model %+v, ask %v", c.body, got.Model, got.Ask)
		}
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "model": map[string]any{"url": "x"}})
}

func TestSandboxModelView(t *testing.T) {
	out := apiSandbox(&sandbox.Sandbox{Name: "a", Ask: true, Model: &sandbox.ModelConfig{Provider: "ollama", Name: "coder", BaseURL: "http://localhost:11434", Context: 8192}})
	m := out.Model
	if m == nil || deref(m.Provider) != "ollama" || deref(m.Name) != "coder" || deref(m.BaseUrl) != "http://localhost:11434" || deref(m.ContextWindow) != 8192 || !deref(out.Ask) {
		t.Errorf("model %+v, ask %v", m, out.Ask)
	}
	if out := apiSandbox(&sandbox.Sandbox{Name: "a"}); out.Model != nil || out.Ask != nil {
		t.Errorf("model %+v, ask %v", out.Model, out.Ask)
	}
}

// The agents tell which model providers they can use.
func TestAgentModelProviders(t *testing.T) {
	h := newHarness(t)
	m := h.withAgentManager()
	for _, name := range []string{"claude", "codex", "gemini", "shell"} {
		ag, _ := agents.Lookup(name)
		m.agents = append(m.agents, sandbox.AgentInfo{Name: name, Builtin: true, Agent: ag})
	}
	var list []api.AgentInfo
	h.expect(http.StatusOK, "GET", "/v1/agents", nil, &list)
	for name, want := range map[string]struct {
		has, not string
		ask      bool
	}{
		"claude": {"anthropic-compatible", "openai-compatible", true},
		"codex":  {"openai-compatible", "anthropic-compatible", true},
		"gemini": {"", "ollama", true},
		"shell":  {"", "ollama", false},
	} {
		i := slices.IndexFunc(list, func(a api.AgentInfo) bool { return a.Name == name })
		if i < 0 {
			t.Fatalf("no agent %s", name)
		}
		got := deref(list[i].ModelProviders)
		if want.has != "" && !slices.Contains(got, want.has) || slices.Contains(got, want.not) || deref(list[i].CanAsk) != want.ask {
			t.Errorf("%s: providers %q, can ask %v", name, got, deref(list[i].CanAsk))
		}
	}
}

// fakeModelManager is a sandbox manager with a check of model servers.
type fakeModelManager struct {
	*fakeManager
	agent string
	req   *sandbox.ModelRequest
	list  bool
	res   *sandbox.ModelCheck
	err   error
}

func (m *fakeModelManager) CheckModel(_ context.Context, agent string, req *sandbox.ModelRequest, list bool) (*sandbox.ModelCheck, error) {
	m.agent, m.req, m.list = agent, req, list
	return m.res, m.err
}

func TestCheckModel(t *testing.T) {
	h := newHarness(t)
	// A manager with no check.
	h.withFakeManager()
	h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "POST", "/v1/models/check", map[string]any{"agent": "claude"})

	m := &fakeModelManager{fakeManager: newFakeManager()}
	h.mgr, h.srv.mgr = m.fakeManager, m
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/models/check", map[string]any{"agent": " "})
	if m.agent != "" {
		t.Errorf("a request with no agent came to the manager: %q", m.agent)
	}

	// The agent uses its own model service.
	m.res = &sandbox.ModelCheck{}
	var res api.ModelCheckResult
	h.expect(http.StatusOK, "POST", "/v1/models/check", map[string]any{"agent": "claude"}, &res)
	if res.Model != nil || res.Models != nil || res.Warnings != nil || m.req != nil || m.list {
		t.Errorf("result %+v, request %+v, list %v", res, m.req, m.list)
	}

	m.res = &sandbox.ModelCheck{
		Model:    &sandbox.ModelConfig{Provider: "ollama", Name: "coder:30b", BaseURL: "http://localhost:11434"},
		Models:   make([]modelserver.Model, maxModelList+1),
		Warnings: []string{"a warning"},
	}
	m.res.Models[0] = modelserver.Model{Name: "coder:30b", Context: 8192}
	h.expect(http.StatusOK, "POST", "/v1/models/check", map[string]any{"agent": "claude", "list_only": true, "model": map[string]any{"provider": "ollama"}}, &res)
	if m.agent != "claude" || !m.list || !reflect.DeepEqual(m.req, &sandbox.ModelRequest{Provider: "ollama"}) {
		t.Errorf("agent %q, request %+v, list %v", m.agent, m.req, m.list)
	}
	if res.Model == nil || deref(res.Model.Name) != "coder:30b" || !slices.Equal(deref(res.Warnings), m.res.Warnings) {
		t.Errorf("result %+v", res)
	}
	if l := deref(res.Models); len(l) != maxModelList || l[0].Name != "coder:30b" || deref(l[0].ContextWindow) != 8192 {
		t.Errorf("%d models", len(l))
	}

	m.err = &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "Ollama does not answer", Hint: "Start it."}
	if e := h.expectError(http.StatusServiceUnavailable, sandbox.CodeUnavailable, "POST", "/v1/models/check", map[string]any{"agent": "claude"}); deref(e.Hint) != "Start it." {
		t.Errorf("error %+v", e)
	}
}
