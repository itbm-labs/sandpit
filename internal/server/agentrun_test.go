package server

import (
	"net/http"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestAgentRun checks the fields for one run of an agent on their way to the
// manager and back.
func TestAgentRun(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", AgentArgs: []string{"--kept"}})
	const exec = "/v1/sandboxes/box/exec"

	var x api.Exec
	h.expect(http.StatusCreated, "POST", exec, map[string]any{"agent": true, "agent_args": []string{"-x"}, "resume": true}, &x)
	if r := mgr.lastExec; r.AgentArgs == nil || !slices.Equal(*r.AgentArgs, []string{"-x"}) || !r.Resume || r.Headless || r.Prompt != "" {
		t.Errorf("exec request %+v", r)
	}
	if x.Started == nil || !*x.Started || x.Resumed == nil || !*x.Resumed || x.Conversation == nil || !*x.Conversation {
		t.Errorf("exec %+v", x)
	}
	// No agent_args means the arguments of the sandbox, and an empty list
	// means no arguments.
	if x.PromptConversation != nil {
		t.Errorf("exec %+v", x)
	}
	h.expect(http.StatusCreated, "POST", exec, map[string]any{"agent": true, "headless": true}, &x)
	if r := mgr.lastExec; r.AgentArgs != nil || !r.Headless {
		t.Errorf("exec request %+v", r)
	}
	if x.PromptConversation == nil || !*x.PromptConversation {
		t.Errorf("exec %+v", x)
	}
	h.expect(http.StatusCreated, "POST", exec, map[string]any{"agent": true, "agent_args": []string{}, "prompt": "fix it"}, nil)
	if r := mgr.lastExec; r.AgentArgs == nil || len(*r.AgentArgs) != 0 || r.Prompt != "fix it" {
		t.Errorf("exec request %+v", r)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", exec, map[string]any{"agent": true, "prompt": ""})
	x = api.Exec{}
	h.expect(http.StatusCreated, "POST", exec, map[string]any{"cmd": []string{"ls"}}, &x)
	if x.Started != nil || x.Resumed != nil || x.Conversation != nil {
		t.Errorf("a command has the fields of an agent: %+v", x)
	}

	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box", nil, &sb)
	if sb.AgentArgs == nil || !slices.Equal(*sb.AgentArgs, []string{"--kept"}) {
		t.Errorf("agent_args %v", sb.AgentArgs)
	}

	for _, tc := range []struct {
		path string
		body any
		want bool
	}{
		{"/v1/sandboxes/box/start", nil, false},
		{"/v1/sandboxes/box/start?start_agent=true", nil, false},
		{"/v1/sandboxes/box/start?start_agent=false", nil, true},
		{"/v1/sandboxes", map[string]any{"agent": "claude"}, false},
		{"/v1/sandboxes", map[string]any{"agent": "claude", "start_agent": false}, true},
	} {
		h.expect(http.StatusAccepted, "POST", tc.path, tc.body, nil)
		if mgr.noAgent != tc.want {
			t.Errorf("%s %v: no agent %v, want %v", tc.path, tc.body, mgr.noAgent, tc.want)
		}
	}

	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.Features == nil || !slices.Contains(*info.Features, api.FeatureAgentRun) {
		t.Errorf("features %v", info.Features)
	}
}
