package sandbox

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// withAgentSettings gives the test host settings for the agents.
func withAgentSettings(models map[string]config.AgentModel, ask map[string]bool) envOpt {
	return func(te *testEnv, _ *Options) { te.settings.AgentModels, te.settings.AgentAsk = models, ask }
}

// A sandbox keeps its model server and its permission prompts when it moves,
// also when the server of the other host does not run.
func TestMoveModel(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	srv := newModels(t, "coder:30b")
	sb := src.create(CreateRequest{Agent: "claude", Name: "mover", Ask: ptrTo(true),
		Model: &ModelRequest{Provider: "ollama", BaseURL: srv.URL}})
	srv.Close()

	plan, _, op := moveSandbox(t, src, dst, "mover", ImportOptions{Start: true})
	if !hasWarning(plan, "coder:30b of Ollama at "+sb.Model.BaseURL) || !hasWarning(plan, "ollama pull coder:30b") {
		t.Errorf("warnings %q", plan.Warnings)
	}
	if w := op.Sandbox.Warnings; !slices.ContainsFunc(w, func(w string) bool { return strings.HasPrefix(w, "Ollama does not answer") }) {
		t.Errorf("warnings of the import: %q", w)
	}
	got := dst.get("mover")
	if !reflect.DeepEqual(got.Model, sb.Model) || !got.Ask {
		t.Fatalf("model %+v, ask %v, want %+v", got.Model, got.Ask, sb.Model)
	}
	if env := dst.drv.spec(got.ID).Guest.Env; env["ANTHROPIC_BASE_URL"] != "http://"+hostView(srv) || env["ANTHROPIC_MODEL"] != "coder:30b" {
		t.Errorf("the agent has the server %q and the model %q", env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_MODEL"])
	}
	if a := dst.decide("mover", netconf.HostName, uint16(srv.Port()), netconf.HostServicesIP, "POST", "/v1/messages"); a != policy.Allow {
		t.Errorf("the sandbox cannot use its server: %s", a)
	}
	if a := dst.decide("mover", netconf.HostName, uint16(srv.Port()), netconf.HostServicesIP, "DELETE", "/api/delete"); a == policy.Allow {
		t.Error("the sandbox can remove a model")
	}
}

// The settings of the target give no model server to a sandbox that had
// none, but they can keep the permission prompts.
func TestMoveModelSettings(t *testing.T) {
	src, _ := newMoveSource(t)
	srv := newModels(t, "coder:30b")
	dst := newMoveTarget(t, withAgentSettings(map[string]config.AgentModel{config.AnyAgent: {Provider: "ollama", BaseURL: srv.URL}}, map[string]bool{"claude": true}))
	src.create(CreateRequest{Agent: "claude", Name: "mover"})
	man, err := src.m.ExportManifest(bg, "mover")
	if err != nil || man.Extensions != nil {
		t.Fatalf("extensions %+v, %v", man.Extensions, err)
	}
	moveSandbox(t, src, dst, "mover", ImportOptions{})
	if got := dst.get("mover"); got.Model != nil || !got.Ask {
		t.Fatalf("model %+v, ask %v", got.Model, got.Ask)
	}
}

func TestCheckImportModel(t *testing.T) {
	setResolver(t, func(string) []string { return nil })
	ollama := move.ModelServer{Provider: "ollama", Name: "coder", BaseURL: "http://localhost:11434"}
	with := func(f func(m *move.ModelServer)) *move.AgentExtension {
		m := ollama
		f(&m)
		return &move.AgentExtension{Model: &m}
	}
	for _, c := range []struct {
		name, agent string
		ext         *move.AgentExtension
		warning     string
		err         string
	}{
		{"remote", "claude", with(func(m *move.ModelServer) { m.BaseURL = "http://models.example.com:11434" }), "http://models.example.com:11434. Make sure that this host can connect", ""},
		{"no command to get a model", "claude", with(func(m *move.ModelServer) { m.Provider, m.BaseURL = "vllm", "http://localhost:8000" }), "coder of vLLM at", ""},
		{"no values", "claude", with(func(m *move.ModelServer) { m.Name = "" }), "", "no provider, no model or no URL"},
		{"bad provider", "claude", with(func(m *move.ModelServer) { m.Provider = "other" }), "", `"other" is not known`},
		{"bad name", "claude", with(func(m *move.ModelServer) { m.Name = "a b" }), "", "bad model"},
		{"bad URL", "claude", with(func(m *move.ModelServer) { m.BaseURL = "file:///etc" }), "", "base URL"},
		{"metadata service", "claude", with(func(m *move.ModelServer) { m.BaseURL = "http://169.254.169.254" }), "", "link-local"},
		{"agent with no model servers", "gemini", with(func(*move.ModelServer) {}), "", "cannot use another model server"},
		{"agent with no permission prompts", "shell", &move.AgentExtension{Ask: true}, "", "no permission prompts"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dst := newMoveTarget(t)
			man := baseManifest("")
			man.Sandbox.Agent = c.agent
			man.Extensions = &move.Extensions{Agent: c.ext}
			plan, err := dst.m.CheckImport(bg, man, ImportOptions{})
			if c.err != "" {
				if xerr := wantCode(t, err, CodeInvalid); !strings.Contains(xerr.Message, c.err) {
					t.Errorf("error %s, want %q", xerr.Message, c.err)
				}
				return
			}
			if err != nil || !plan.OK || !hasWarning(plan, c.warning) {
				t.Fatalf("plan %+v, %v", plan, err)
			}
		})
	}
}
