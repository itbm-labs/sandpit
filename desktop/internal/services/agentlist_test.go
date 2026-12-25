package services

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestAgents(t *testing.T) {
	e := newEnv(t)
	e.srv.AddAgentFile("version: 1\nname: mine\ndescription: My agent\nimage: alpine:3.22\ncommand: [mine]\n")
	e.srv.AddAgentFile("version: 1\nname: claude\nenv: {A: b}\n")
	bad := "broken.yaml:3:1: \x1b[2J unknown key\n" + strings.Repeat("x", 5000)
	e.srv.SetAgentInfo(api.AgentInfo{Name: "broken", Source: api.AgentSourceUser, Error: &bad})
	e.srv.SetAgentInfo(api.AgentInfo{Name: "evil\x1b[2J", Source: api.AgentSourceUser})

	got, err := e.set.Sandbox.Agents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	find := func(name string) AgentChoice {
		i := slices.IndexFunc(got, func(a AgentChoice) bool { return a.Name == name })
		if i < 0 {
			t.Fatalf("no agent %q in %+v", name, got)
		}
		return got[i]
	}
	if a, want := find("mine"), (AgentChoice{Name: "mine", Description: "My agent", Own: true}); a != want {
		t.Errorf("mine: got %+v, want %+v", a, want)
	}
	if a := find("claude"); !a.Own || !a.Changed || a.Error != "" {
		t.Errorf("claude: %+v", a)
	}
	if a := find("codex"); a.Own || a.Changed || a.Description == "" {
		t.Errorf("codex: %+v", a)
	}
	if a := find("broken"); !a.Own || strings.ContainsAny(a.Error, "\x1b\n") || len(a.Error) > maxAgentErr+3 || !strings.HasPrefix(a.Error, "broken.yaml:3:1:") {
		t.Errorf("broken: %+v", a)
	}
	for _, a := range got {
		if strings.Contains(a.Name, "evil") {
			t.Errorf("the list has an agent with a name that is not valid: %q", a.Name)
		}
	}

	// An older daemon has only the built-in agents, and does not list them.
	e.srv.SetNoAgents()
	got, err = e.set.Sandbox.Agents(t.Context())
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("an older daemon: got %+v, %v", got, err)
	}
}
