package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeSettings(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The value of an agent is a template reference, as in older versions, or a
// map.
func TestAgents(t *testing.T) {
	s, err := Load(writeSettings(t, `agents:
  claude: ghcr.io/example/claude:1
  codex:
    template: ghcr.io/example/codex:1
  copilot:
    version: latest
  gemini: {version: 0.71.1}
  docker-agent: {version: 1.2.3}
  kiro: ~
  opencode: {version: pinned}
  shell: ghcr.io/example/shell:1
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Agent{
		"claude":       {Template: "ghcr.io/example/claude:1"},
		"codex":        {Template: "ghcr.io/example/codex:1"},
		"copilot":      {Version: "latest"},
		"gemini":       {Version: "0.71.1"},
		"docker-agent": {Version: "1.2.3"},
		"kiro":         {},
		"opencode":     {Version: "pinned"},
		"shell":        {Template: "ghcr.io/example/shell:1"},
	}
	if !reflect.DeepEqual(s.Agents, want) {
		t.Errorf("agents %+v, want %+v", s.Agents, want)
	}
	for name, want := range map[string]string{
		"claude": "pinned", "copilot": "latest", "gemini": "0.71.1", "docker-agent": "v1.2.3", "opencode": "pinned", "shell": "pinned", "none": "pinned",
	} {
		if got := s.AgentVersion(name); got != want {
			t.Errorf("AgentVersion(%s) = %q, want %q", name, got, want)
		}
	}
}

// A short name of a base template keeps the default template of the agent,
// with the version of the settings.
func TestAgentBase(t *testing.T) {
	s, err := Load(writeSettings(t, `agents:
  claude: docker
  codex: {template: " full ", version: latest}
  gemini: ghcr.io/example/gemini:1
  kiro: docker:latest
templates:
  base_image: registry.example.com/base:7
`))
	if err != nil {
		t.Fatal(err)
	}
	const mine = "registry.example.com/base:7"
	for name, want := range map[string]struct{ template, base, version string }{
		"claude":   {"", "ghcr.io/itbm-labs/sandpit/base:1-docker", "pinned"},
		"codex":    {"", "ghcr.io/itbm-labs/sandpit/base:1", "latest"},
		"gemini":   {"ghcr.io/example/gemini:1", mine, "pinned"},
		"kiro":     {"docker:latest", mine, "pinned"},
		"opencode": {"", mine, "pinned"},
	} {
		if tp, b, v := s.AgentTemplate(name), s.AgentBase(name), s.AgentVersion(name); tp != want.template || b != want.base || v != want.version {
			t.Errorf("%s: template %q, base %q, version %q, want %+v", name, tp, b, v, want)
		}
	}
}

func TestAgentsErrors(t *testing.T) {
	for text, want := range map[string]string{
		"claude: {version: newest}":                            `agents.claude.version: "newest" is not a version, for example 1.2.3; use pinned, latest or a version number`,
		"claude: {version: 1.2}":                               `"1.2" is not a version`,
		"claude: {version: 1.2.3/../x}":                        "is not a version",
		"claude: {version: latest, template: x}":               "agents.claude: set template or version, not both",
		"shell: {version: latest}":                             `agents.shell.version: the agent "shell" has no version in Sandpit; the agents with a version are claude, codex, copilot, docker-agent, gemini, kiro, opencode`,
		"nope: {version: pinned}":                              "has no version in Sandpit",
		"claude: [x]":                                          "cannot unmarshal",
		"claude: {version: [x]}":                               "cannot unmarshal",
		"claude: {version: " + strings.Repeat("1", 5000) + "}": "is not a version",
	} {
		_, err := Load(writeSettings(t, "agents:\n  "+text+"\n"))
		var fe *FileError
		if !errors.As(err, &fe) || !strings.Contains(err.Error(), want) || len(err.Error()) > 1000 {
			t.Errorf("%.100s: error %v, want %q", text, err, want)
		}
	}
}

func TestSetAgentVersion(t *testing.T) {
	for _, tc := range []struct{ name, in, agent, version, want string }{
		{"no file", "", "claude", "latest", "agents:\n  claude:\n    version: latest\n"},
		{"pinned is the default", "backend: gvisor\n", "claude", "pinned", "backend: gvisor\n"},
		{"a null map", "agents: ~\n", "claude", "2.1.400", "agents:\n  claude:\n    version: 2.1.400\n"},
		{"a null agent", "agents:\n  claude: # mine\n", "claude", "latest", "agents:\n  claude: # mine\n    version: latest\n"},
		{"the form of the vendor", "", "docker-agent", "1.2.3", "agents:\n  docker-agent:\n    version: v1.2.3\n"},
		{"back to pinned", "agents:\n  claude:\n    version: latest # why\n", "claude", "pinned", "agents:\n  claude:\n    version: pinned # why\n"},
		{"other agents", "# my settings\nagents:\n  # my image\n  codex: ghcr.io/example/codex:1\nbackend: gvisor # pinned\n", "claude", "latest",
			"# my settings\nagents:\n  # my image\n  codex: ghcr.io/example/codex:1\n  claude:\n    version: latest\nbackend: gvisor # pinned\n"},
		{"a base template", "agents:\n  claude: docker # with Docker\n", "claude", "latest", "agents:\n  claude:\n    template: docker # with Docker\n    version: latest\n"},
		{"a base template in a map", "agents:\n  claude:\n    template: full\n", "claude", "latest", "agents:\n  claude:\n    template: full\n    version: latest\n"},
		{"an empty template", "agents:\n  claude: {template: \"\"}\n", "claude", "latest", "agents:\n  claude: {template: \"\", version: latest}\n"},
	} {
		p := writeSettings(t, tc.in)
		l, err := NewLive(p)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if err := l.SetAgentVersion(tc.agent, tc.version); err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if b, _ := os.ReadFile(p); string(b) != tc.want {
			t.Errorf("%s: the file is\n%s\nwant\n%s", tc.name, b, tc.want)
		}
		want, _ := ParseAgentVersion(tc.agent, tc.version)
		if got := l.Get().AgentVersion(tc.agent); got != want {
			t.Errorf("%s: version %q, want %q", tc.name, got, want)
		}
	}
}

func TestSetAgentVersionErrors(t *testing.T) {
	for _, tc := range []struct{ name, in, agent, version, want string }{
		{"a template", "agents:\n  claude: ghcr.io/example/claude:1\n", "claude", "latest", ErrAgentTemplate.Error()},
		{"a template in a map", "agents:\n  claude: {template: x}\n", "claude", "latest", ErrAgentTemplate.Error()},
		{"a bad version", "", "claude", "newest", "is not a version"},
		{"no version", "", "claude", "", "is not a version"},
		{"another agent", "", "shell", "latest", "has no version"},
		{"an alias", "x: &a {codex: y}\nagents: *a\n", "claude", "latest", "change it with an editor"},
	} {
		p := writeSettings(t, tc.in)
		l, err := NewLive(p)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if err := l.SetAgentVersion(tc.agent, tc.version); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", tc.name, err, tc.want)
		}
		if b, _ := os.ReadFile(p); string(b) != tc.in {
			t.Errorf("%s: the file changed:\n%s", tc.name, b)
		}
	}
	// A file with an error does not change.
	p := writeSettings(t, "mcp:\n  call_timeout: 1h\n")
	l, _ := NewLive(p)
	var fe *FileError
	if err := l.SetAgentVersion("claude", "latest"); !errors.As(err, &fe) {
		t.Errorf("error %v, want a *FileError", err)
	}
}
