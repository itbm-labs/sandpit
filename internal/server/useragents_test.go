package server

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeAgentManager adds the agent methods to the fake manager.
type fakeAgentManager struct {
	*fakeManager

	list    []sandbox.AgentInfo
	puts    []string
	removed []string
	err     error
}

func (h *harness) withAgentManager() *fakeAgentManager {
	m := &fakeAgentManager{fakeManager: newFakeManager()}
	h.mgr = m.fakeManager
	h.srv.mgr = m
	return m
}

func (m *fakeAgentManager) Agents() ([]sandbox.AgentInfo, error) { return m.list, m.err }

func (m *fakeAgentManager) Agent(name string) (sandbox.AgentInfo, error) {
	if m.err != nil {
		return sandbox.AgentInfo{}, m.err
	}
	i := slices.IndexFunc(m.list, func(a sandbox.AgentInfo) bool { return a.Name == name })
	if i < 0 {
		return sandbox.AgentInfo{}, &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no agent " + name}
	}
	return m.list[i], nil
}

func (m *fakeAgentManager) PutAgent(text, origin string, replace bool) (sandbox.AgentInfo, error) {
	if m.err != nil {
		return sandbox.AgentInfo{}, m.err
	}
	m.puts = append(m.puts, origin)
	if replace {
		m.puts = append(m.puts, "replace")
	}
	return userAgentInfo(text), nil
}

func (m *fakeAgentManager) RemoveAgent(name string) error {
	m.removed = append(m.removed, name)
	return m.err
}

// userAgentInfo returns the info of an agent file, as the manager makes it.
func userAgentInfo(text string) sandbox.AgentInfo {
	def, err := agentdef.Parse("mine.yaml", []byte(text))
	info := sandbox.AgentInfo{Name: "mine", File: &agentdef.Entry{Name: "mine", Path: "/state/agents/mine.yaml", Text: text, Def: def, Err: err}}
	if err != nil {
		info.Err = &sandbox.Error{Code: sandbox.CodeInvalid, Message: err.Error()}
		return info
	}
	info.Name, info.File.Name = def.Name, def.Name
	info.Agent = def.Adapter(nil)
	return info
}

const agentText = `version: 1
name: mine
description: My agent
build:
  base: node:22-bookworm
  install:
    - npm install -g mine
    - {run: mine --version, user: agent}
  hosts: [registry.npmjs.org]
command: [mine]
permission_flags: [--yes]
prompt: [mine, -p, "{prompt}"]
resume: [--continue]
env: {MINE: "1"}
services: [openai]
hosts: [api.openai.com]
files: [{path: ~/.mine/a.json, text: "{}"}]
workspace_trust: {path: ~/.mine/trust.json, text: "{workspace}"}
`

func TestAgentsNeedAgentManager(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/agents", nil)
	h.withFakeManager()
	for _, rt := range []stubRoute{
		{"GET", "/v1/agents", nil},
		{"GET", "/v1/agents/claude", nil},
		{"POST", "/v1/agents", api.AgentAdd{Definition: agentText}},
		{"DELETE", "/v1/agents/mine", nil},
	} {
		h.expectError(http.StatusNotImplemented, "not_implemented", rt.method, rt.path, rt.body)
	}
}

func TestListAgents(t *testing.T) {
	h := newHarness(t)
	m := h.withAgentManager()
	claude, _ := agents.Lookup("claude")
	mine := userAgentInfo(agentText)
	mine.Template, mine.CustomTemplate, mine.TemplateReady, mine.TemplateID = "sandpit.invalid/agents/mine:x", true, true, "sha256:1"
	broken := userAgentInfo("version: 1\nname: mine\ncomand: [x]\n")
	kit := userAgentInfo("version: 1\nname: kitty\nkits:\n  - docker.io/acme/kitty:1\n  - {ref: docker.io/acme/lint:2, args: {level: high}}\nhosts: [example.com]\n")
	over := userAgentInfo("version: 1\nname: claude\npermission_flags: [--permission-mode, plan]\n")
	over.Builtin = true
	m.list = []sandbox.AgentInfo{
		{Name: "claude", Builtin: true, Agent: claude, Template: "sandpit.invalid/claude:1", Official: "claude"},
		mine, broken, kit, over,
	}
	var list []api.AgentInfo
	h.expect(http.StatusOK, "GET", "/v1/agents", nil, &list)
	if len(list) != 5 {
		t.Fatalf("list = %+v", list)
	}

	c := list[0]
	if c.Source != api.AgentSourceBuiltin || c.Overrides != nil || c.File != nil || c.Description != claude.Description ||
		deref(c.Template) != "sandpit.invalid/claude:1" || deref(c.OfficialTemplate) != "claude" || c.TemplateReady || c.TemplateId != nil ||
		!slices.Equal(deref(c.Command), claude.Command) || !slices.Contains(deref(c.Prompt), "{prompt}") || !slices.Equal(deref(c.Services), claude.Services) {
		t.Errorf("built-in agent = %+v", c)
	}

	want := api.AgentInfo{
		Name: "mine", Description: "My agent", Source: api.AgentSourceUser, File: ptr("/state/agents/mine.yaml"),
		Template: ptr("sandpit.invalid/agents/mine:x"), CustomTemplate: true, TemplateReady: true, TemplateId: ptr("sha256:1"),
		Command: &[]string{"mine", "--yes"}, Prompt: &[]string{"mine", "-p", "{prompt}", "--yes"}, PermissionFlags: &[]string{"--yes"}, CanAsk: ptr(true),
		Resume: &[]string{"--continue"}, Env: &map[string]string{"MINE": "1"}, Services: &[]string{"openai"}, Hosts: &[]string{"api.openai.com"},
		Files: &[]string{"~/.mine/a.json", "~/.mine/trust.json"},
		Build: &api.AgentBuild{Base: ptr("node:22-bookworm"), Hosts: &[]string{"registry.npmjs.org"}, Install: []api.AgentInstall{
			{Run: "npm install -g mine", User: api.AgentInstallUserRoot}, {Run: "mine --version", User: api.AgentInstallUserAgent}}},
	}
	if !reflect.DeepEqual(list[1], want) {
		t.Errorf("agent of the user = %+v\nwant %+v", list[1], want)
	}

	if b := list[2]; b.Source != api.AgentSourceUser || !strings.Contains(deref(b.Error), `mine.yaml:3:1: unknown key "comand"`) || b.Command != nil || b.Definition != nil {
		t.Errorf("agent with a bad file = %+v", b)
	}
	k := list[3]
	if k.Kits == nil || len(*k.Kits) != 2 || (*k.Kits)[0].Ref != "docker.io/acme/kitty:1" || (*(*k.Kits)[1].Args)["level"] != "high" ||
		k.Command != nil || k.Template != nil || !slices.Equal(deref(k.Hosts), []string{"example.com"}) {
		t.Errorf("agent of kits = %+v", k)
	}
	if o := list[4]; !deref(o.Overrides) || deref(o.Extends) != "claude" || !slices.Contains(deref(o.Command), "plan") {
		t.Errorf("changed built-in agent = %+v", o)
	}

	// Only the answer for one agent has the text of the file.
	var one api.AgentInfo
	h.expect(http.StatusOK, "GET", "/v1/agents/mine", nil, &one)
	if deref(one.Definition) != agentText {
		t.Errorf("definition = %q", deref(one.Definition))
	}
	m.list = []sandbox.AgentInfo{userAgentInfo("\xff")}
	h.expect(http.StatusOK, "GET", "/v1/agents/mine", nil, &one)
	if deref(one.Definition) != "\uFFFD" || deref(one.Error) == "" {
		t.Errorf("file with a bad byte: %q, error %q", deref(one.Definition), deref(one.Error))
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/agents/nosuch", nil)
	m.err = errors.New("boom")
	h.expectError(http.StatusInternalServerError, "internal", "GET", "/v1/agents", nil)
}

func TestAddAgent(t *testing.T) {
	h := newHarness(t)
	m := h.withAgentManager()
	var got api.AgentInfo
	h.expect(http.StatusCreated, "POST", "/v1/agents", api.AgentAdd{Definition: agentText, Origin: ptr("https://example.com/a.yaml"), Replace: ptr(true)}, &got)
	if got.Name != "mine" || deref(got.Definition) != agentText || !slices.Equal(m.puts, []string{"https://example.com/a.yaml", "replace"}) {
		t.Errorf("answer %+v, calls %q", got, m.puts)
	}
	m.puts = nil
	for name, body := range map[string]api.AgentAdd{
		"empty":       {Definition: " \n"},
		"long":        {Definition: "#" + strings.Repeat("a", agentdef.MaxFileSize)},
		"long origin": {Definition: agentText, Origin: ptr(strings.Repeat("a", maxAgentOrigin+1))},
	} {
		if e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/agents", body); e.Message == "" {
			t.Errorf("%s: no message", name)
		}
	}
	if len(m.puts) != 0 {
		t.Errorf("the manager got %q", m.puts)
	}
	m.err = &sandbox.Error{Code: sandbox.CodeConflict, Message: "exists", Hint: "use --replace"}
	if e := h.expectError(http.StatusConflict, "conflict", "POST", "/v1/agents", api.AgentAdd{Definition: agentText}); deref(e.Hint) != "use --replace" {
		t.Errorf("error %+v", e)
	}
}

func TestRemoveAgent(t *testing.T) {
	h := newHarness(t)
	m := h.withAgentManager()
	h.expect(http.StatusNoContent, "DELETE", "/v1/agents/mine", nil, nil)
	if !slices.Equal(m.removed, []string{"mine"}) {
		t.Errorf("removed %q", m.removed)
	}
	m.err = &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no agent"}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/agents/mine", nil)
}
