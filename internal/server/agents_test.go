package server

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The list has the version of each agent, and a check asks the vendors.
func TestListAgentVersions(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", http.MethodGet, "/v1/agents", nil)
	m := h.withFakeManager()
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	m.agents = []sandbox.AgentInfo{
		{Name: "claude", Agent: agents.Agent{Description: "Claude Code"}, Setting: "latest", Version: "2.2.0", PinnedVersion: "2.1.0", LatestVersion: "2.2.0", CheckedAt: at,
			CheckError: &sandbox.Error{Code: "unavailable", Message: "no answer"}, Template: "sandpit.invalid/claude-code:1", TemplateReady: true, TemplateID: "abc", Bases: []string{"slim", "full"}},
		{Name: "shell", Agent: agents.Agent{Description: "A shell"}, Template: "example.com/base:1"},
	}
	var got []api.AgentInfo
	h.expect(http.StatusOK, http.MethodGet, "/v1/agents", nil, &got)
	want := []api.AgentInfo{
		{Name: "claude", Description: "Claude Code", Source: api.AgentSourceBuiltin, VersionSetting: ptr("latest"), Version: ptr("2.2.0"), PinnedVersion: ptr("2.1.0"), LatestVersion: ptr("2.2.0"),
			CheckedAt: &at, CheckError: ptr("no answer"), Template: ptr("sandpit.invalid/claude-code:1"), TemplateReady: true, TemplateId: ptr("abc"),
			TemplateBases: &[]string{"slim", "full"}},
		{Name: "shell", Description: "A shell", Source: api.AgentSourceBuiltin, Template: ptr("example.com/base:1")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("agents %+v, want %+v", got, want)
	}
	if m.agentCheck {
		t.Error("the list asked the vendors")
	}
	h.expect(http.StatusOK, http.MethodGet, "/v1/agents?check=true", nil, &got)
	if !m.agentCheck {
		t.Error("the check did not ask the vendors")
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodGet, "/v1/agents?check=perhaps", nil)
}

func TestUpdateAgent(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	var op api.Operation
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/agents/claude/update", map[string]string{}, &op)
	if op.Kind != api.OperationKindAgentUpdate || deref(op.Target) != "claude" {
		t.Errorf("operation %+v", op)
	}
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/agents/codex/update", map[string]string{"version": " 1.2.3 "}, &op)
	if want := []string{"claude@", "codex@1.2.3"}; !slices.Equal(m.updates, want) {
		t.Errorf("updates %q, want %q", m.updates, want)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/agents/codex/update", map[string]string{"version": " "})
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/agents/codex/update", map[string]string{"versoin": "1"})
	m.errs = map[string]error{"UpdateAgent": &sandbox.Error{Code: sandbox.CodeConflict, Message: "the settings have a template", Hint: "Remove it."}}
	h.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/agents/claude/update", map[string]string{})
}

// An agent update changes the settings of the daemon, so the start and the
// cancel need the admin scope. A check for new versions needs the run
// scope.
func TestAgentScopes(t *testing.T) {
	th := newTokenHarness(t)
	mgr := th.withFakeManager()
	_, read := th.token("viewer", tokens.ScopeRead)
	_, run := th.token("ci", tokens.ScopeRun)
	_, admin := th.token("root", tokens.ScopeAdmin)
	if a := th.send(TransportSSH, "GET", "/v1/agents", read, nil); a.status != http.StatusOK {
		t.Errorf("list: status %d %s", a.status, a.body)
	}
	if a := th.send(TransportSSH, "GET", "/v1/agents?check=true", read, nil); a.status != http.StatusForbidden || mgr.agentCheck {
		t.Errorf("read check: status %d %s", a.status, a.body)
	}
	if a := th.send(TransportSSH, "GET", "/v1/agents?check=true", run, nil); a.status != http.StatusOK || !mgr.agentCheck {
		t.Errorf("run check: status %d %s", a.status, a.body)
	}
	if a := th.send(TransportSSH, "POST", "/v1/agents/claude/update", run, map[string]string{}); a.status != http.StatusForbidden {
		t.Errorf("run update: status %d %s", a.status, a.body)
	}
	if a := th.send(TransportSSH, "POST", "/v1/agents/claude/update", admin, map[string]string{}); a.status != http.StatusAccepted {
		t.Errorf("admin update: status %d %s", a.status, a.body)
	}
	op, err := mgr.UpdateAgent(context.Background(), "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	if a := th.send(TransportSSH, "DELETE", "/v1/operations/"+op.ID, run, nil); a.status != http.StatusForbidden || !strings.Contains(string(a.body), "agent update") {
		t.Errorf("run cancel: status %d %s", a.status, a.body)
	}
}

// A pull with an agent makes the template of the agent. ref is then the base
// image, and an empty text is the one of a new sandbox.
func TestMakeAgentTemplate(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	var op api.Operation
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/pull", map[string]string{"ref": "", "agent": "claude"}, &op)
	if op.Kind != api.OperationKindTemplatePull || op.Warnings != nil {
		t.Errorf("operation %+v", op)
	}
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/pull", map[string]string{"ref": " docker ", "agent": " codex "}, &op)
	if want := []string{"claude@", "codex@docker"}; !slices.Equal(m.agentTmpls, want) {
		t.Errorf("calls %q, want %q", m.agentTmpls, want)
	}
	m.errs = map[string]error{"MakeAgentTemplate": &sandbox.Error{Code: sandbox.CodeInvalid, Message: "no agent nosuch"}}
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/templates/pull", map[string]string{"ref": "", "agent": "nosuch"})
	// With no agent, the reference is necessary.
	h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/templates/pull", map[string]string{"ref": "", "agent": " "})
}

// The answer for an operation has its warnings.
func TestOperationWarnings(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	m.ops["op1"] = &sandbox.Operation{ID: "op1", Kind: sandbox.OpTemplatePull, State: sandbox.OpSucceeded, Warnings: []string{"uses full"}}
	var op api.Operation
	h.expect(http.StatusOK, http.MethodGet, "/v1/operations/op1", nil, &op)
	if op.Warnings == nil || !slices.Equal(*op.Warnings, []string{"uses full"}) {
		t.Errorf("operation %+v", op)
	}
}

// The version of the agent comes from a label of the image.
func TestTemplateAgentVersion(t *testing.T) {
	for label, want := range map[string]*string{"1.2.3": ptr("1.2.3"), "": nil, "\x1b[2J": nil} {
		tm := &templates.Template{ID: "abc", Config: templates.ImageConfig{Labels: map[string]string{templates.LabelAgentVersion: label}}}
		if got := apiTemplate(sandbox.TemplateInfo{Template: tm}).AgentVersion; !reflect.DeepEqual(got, want) {
			t.Errorf("label %q: version %v", label, got)
		}
	}
}
