package agents

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestAvailable checks the set of agents that this version of Sandpit
// supports. Change the table only in the change that adds support for an
// agent.
func TestAvailable(t *testing.T) {
	want := map[string]bool{
		"claude":       true,
		"codex":        true,
		"gemini":       true,
		"shell":        true,
		"copilot":      true,
		"opencode":     true,
		"kiro":         true,
		"docker-agent": true,
		"antigravity":  true,
		"cursor":       true,
		"droid":        true,
		"goose":        true,
		"grok":         true,
		"pi":           true,
	}
	all := Builtin()
	if len(all) != len(want) {
		t.Errorf("%d adapters, want %d", len(all), len(want))
	}
	for _, a := range all {
		w, ok := want[a.Name]
		if !ok {
			t.Errorf("%s: not in the table of the test", a.Name)
			continue
		}
		if a.Available() != w {
			t.Errorf("%s: available %v, want %v", a.Name, a.Available(), w)
		}
		// The agents of phase 1 are always available, so an agent that is
		// not available has a phase of 2 or more.
		if !a.Available() && a.Phase < 2 {
			t.Errorf("%s: not available, but phase %d", a.Name, a.Phase)
		}
		if a.Available() && a.Template == "" {
			t.Errorf("%s: available, but no template", a.Name)
		}
		l, ok := Lookup(a.Name)
		if !ok || l.Available() != a.Available() {
			t.Errorf("Lookup(%s): available %v, want %v", a.Name, l.Available(), a.Available())
		}
		labels := map[string]string{labelCommand: `["x"]`, labelServices: `["github"]`}
		if got := a.WithLabels(labels); got.Available() != a.Available() {
			t.Errorf("%s: WithLabels changes available to %v", a.Name, got.Available())
		}
	}
}

func TestAvailableOnlyFromTable(t *testing.T) {
	if (Agent{Name: "claude", Phase: 1}).Available() {
		t.Error("an Agent that a caller makes is available")
	}
	// The flag is not data of the JSON form, so the JSON form stays the
	// same.
	a, _ := Lookup("claude")
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "available") {
		t.Errorf("JSON %s has the flag", b)
	}
	var back Agent
	if err := json.Unmarshal(b, &back); err != nil || back.Available() {
		t.Errorf("decoded agent: available %v, err %v", back.Available(), err)
	}
}
