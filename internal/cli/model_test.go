package cli

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// lastCreate returns the body of the last create request.
func (h *harness) lastCreate() api.SandboxCreate {
	h.t.Helper()
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes")
	if len(reqs) == 0 {
		h.t.Fatal("no create request")
	}
	var body api.SandboxCreate
	if err := json.Unmarshal(reqs[len(reqs)-1].Body, &body); err != nil {
		h.t.Fatal(err)
	}
	return body
}

func TestRunModelFlags(t *testing.T) {
	h := newHarness(t)
	h.srv.Models = map[string][]api.ModelInfo{"ollama": {{Name: "coder:30b"}}}
	ws := h.workspace("app")
	h.mustRun(0, "run", "claude", ws, "-d", "--provider", "ollama", "--model", "coder:30b", "--base-url", "http://localhost:11435", "--context-window", "65536", "--ask")
	want := &api.ModelServer{Provider: ptr("ollama"), Name: ptr("coder:30b"), BaseUrl: ptr("http://localhost:11435"), ContextWindow: ptr(65536)}
	if got := h.lastCreate(); !reflect.DeepEqual(got.Model, want) || got.Ask == nil || !*got.Ask {
		t.Errorf("model %+v, ask %v", got.Model, got.Ask)
	}
	h.mustRun(0, "inspect", "claude-app")
	hasAll(t, "inspect", h.out(), "coder:30b, Ollama at http://localhost:11435, 65536 tokens", "Permission prompts:")

	// With no flag, the request leaves the choice to the settings.
	h.mustRun(0, "create", "claude", "--mode", "mountless", "--name", "plain")
	if got := h.lastCreate(); got.Model != nil || got.Ask != nil {
		t.Errorf("model %+v, ask %v", got.Model, got.Ask)
	}
	h.mustRun(0, "create", "claude", "--mode", "mountless", "--name", "own", "--provider", "none", "--ask=false")
	if got := h.lastCreate(); got.Model == nil || *got.Model.Provider != "none" || got.Ask == nil || *got.Ask {
		t.Errorf("model %+v, ask %v", got.Model, got.Ask)
	}
	for _, args := range [][]string{{"--provider", ""}, {"--model", " "}, {"--context-window", "0"}, {"--context-window", "-1"}} {
		h.mustRun(125, append([]string{"create", "claude"}, args...)...)
	}

	// The error of the daemon names the server.
	h.mustRun(125, "create", "claude", "--name", "bad", "--mode", "mountless", "--provider", "lmstudio", "--model", "x")
	hasAll(t, "stderr", h.errs(), "LM Studio does not answer at http://localhost:1234", "lms server start")
}

// A sandbox that exists keeps its model server, and a run tells when the
// flags ask for another one or when the server does not run any more.
func TestRunModelExisting(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws, State: api.SandboxStateRunning,
		Model: &api.ModelServer{Provider: ptr("ollama"), Name: ptr("coder"), BaseUrl: ptr("http://localhost:11434")}})
	h.srv.Models = map[string][]api.ModelInfo{"ollama": {{Name: "coder"}}}
	h.mustRun(0, "run", "claude", ws, "-d", "--provider", "ollama", "--model", "coder")
	if strings.Contains(h.errs(), "Ollama") || strings.Contains(h.errs(), "no effect") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(125, "run", "claude", ws, "-d", "--provider", "none")
	hasAll(t, "stderr", h.errs(), "sandbox claude-app exists with another model")

	// The change of the permission prompts needs a stopped sandbox.
	h.mustRun(125, "run", "claude", ws, "-d", "--ask")
	hasAll(t, "stderr", h.errs(), "sandpit stop claude-app")
	h.mustRun(0, "stop", "claude-app")
	h.mustRun(0, "run", "claude", ws, "-d", "--ask")
	h.mustRun(0, "inspect", "claude-app")
	hasAll(t, "inspect", h.out(), "Permission prompts:")

	h.srv.Lock()
	h.srv.Models = nil
	h.srv.Unlock()
	h.mustRun(0, "run", "claude", ws, "-d")
	hasAll(t, "stderr", h.errs(), "Ollama does not answer at http://localhost:11434", "ollama serve")
	h.mustRun(0, "stop", "claude-app")
	h.mustRun(0, "start", "claude-app")
	hasAll(t, "stderr", h.errs(), "Ollama does not answer at http://localhost:11434")
}

func TestRunModelOldDaemon(t *testing.T) {
	h := newHarness(t)
	h.srv.NoModels = true
	h.mustRun(125, "create", "claude", "--mode", "mountless", "--provider", "ollama")
	hasAll(t, "stderr", h.errs(), "the daemon is older than this CLI and cannot use --provider and --model", "sandpit daemon restart")
	h.mustRun(125, "create", "claude", "--mode", "mountless", "--ask")
	hasAll(t, "stderr", h.errs(), "the daemon is older than this CLI and cannot use --ask")
	h.mustRun(0, "create", "claude", "--mode", "mountless")
}

func TestCompleteModelFlags(t *testing.T) {
	h := newHarness(t)
	h.srv.Models = map[string][]api.ModelInfo{"ollama": {{Name: "coder:30b"}, {Name: "bad\x1bname"}, {Name: "tiny"}}}
	h.mustRun(0, "__complete", "run", "claude", "--provider", "")
	hasAll(t, "providers of claude", h.out(), "ollama", "anthropic-compatible", "none")
	if strings.Contains(h.out(), "openai-compatible") {
		t.Errorf("claude cannot use the OpenAI API: %q", h.out())
	}
	h.mustRun(0, "__complete", "run", "claude", "--provider", "ollama", "--model", "")
	hasAll(t, "models", h.out(), "coder:30b", "tiny")
	if strings.Contains(h.out(), "bad") {
		t.Errorf("a name with a control character: %q", h.out())
	}
}

// A model server that does not run stops the run before the create: there, the
// daemon can make the template, which can take some minutes.
func TestRunModelBeforeCreate(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	officialHost(t, h, base, mustOfficialRef(t, "claude-code", base))
	ws := h.workspace("app")
	h.mustRun(125, "run", "claude", ws, "-d", "--provider", "ollama", "--model", "coder")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d creates for a server that does not run: %s", n, h.errs())
	}
	hasAll(t, "stderr", h.errs(), "Ollama does not answer")
	h.srv.Lock()
	h.srv.Models = map[string][]api.ModelInfo{"ollama": {{Name: "coder"}}}
	h.srv.Unlock()
	h.mustRun(0, "run", "claude", ws, "-d", "--provider", "ollama", "--model", "coder")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 {
		t.Errorf("%d creates", n)
	}
}
