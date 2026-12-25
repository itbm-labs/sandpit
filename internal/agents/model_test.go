package agents

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func modelServer(a Agent) ModelServer {
	s := ModelServer{Name: "coder:30b", URL: "http://host.sandpit.internal:11434", Key: "the-key", Context: 65536, Local: true}
	if a.Model.API != APIAnthropic {
		s.URL += "/v1"
	}
	return s
}

func lookupAgent(t *testing.T, name string) Agent {
	t.Helper()
	a, ok := Lookup(name)
	if !ok {
		t.Fatalf("no agent %s", name)
	}
	return a
}

// Each model adapter gives the agent the URL, the model and the key, and
// valid files.
func TestModelSettings(t *testing.T) {
	var names []string
	for _, a := range Builtin() {
		if a.Model == nil {
			if _, ok := a.ModelSettings(ModelServer{}); ok {
				t.Errorf("%s has settings and no adapter", a.Name)
			}
			continue
		}
		names = append(names, a.Name)
		if !slices.Contains([]string{APIAnthropic, APIOpenAIChat, APIOpenAIResponses}, a.Model.API) {
			t.Errorf("%s has the API %q", a.Name, a.Model.API)
		}
		srv := modelServer(a)
		s, ok := a.ModelSettings(srv)
		if !ok {
			t.Errorf("%s has no settings", a.Name)
			continue
		}
		var all strings.Builder
		for k, v := range s.Env {
			if !validEnvName(k) || !validArg(v) {
				t.Errorf("%s: the variable %q=%q is not valid", a.Name, k, v)
			}
			all.WriteString(v + "\n")
		}
		var files []guestproto.AgentFile
		var paths []string
		for _, f := range s.Files {
			files = append(files, guestproto.AgentFile{Path: f.Path, Merge: f.Merge, Mode: f.Mode, Format: f.Format, Under: f.Under})
			paths = append(paths, "~/"+f.Path)
			b, _ := json.Marshal(f.Merge)
			all.Write(b)
		}
		var keys []guestproto.TOMLKeys
		for _, k := range s.Keys {
			keys = append(keys, guestproto.TOMLKeys{Path: k.Path, Set: k.Set})
			paths = append(paths, "~/"+k.Path)
			b, _ := json.Marshal(k.Set)
			all.Write(b)
		}
		if err := guestproto.ValidateAgentFiles(files); err != nil {
			t.Errorf("%s: %v", a.Name, err)
		}
		if err := guestproto.ValidateTOMLKeys(keys); err != nil {
			t.Errorf("%s: %v", a.Name, err)
		}
		slices.Sort(paths)
		if !slices.Equal(slices.Compact(paths), slices.Sorted(slices.Values(a.Model.StatePaths))) {
			t.Errorf("%s writes the files %q, and its state paths are %q", a.Name, paths, a.Model.StatePaths)
		}
		for _, want := range []string{srv.Name, srv.URL, srv.Key} {
			if !strings.Contains(all.String(), want) {
				t.Errorf("the settings of %s do not have %q:\n%s", a.Name, want, all.String())
			}
		}
		if a.Name != "copilot" && !strings.Contains(all.String(), "65536") {
			t.Errorf("the settings of %s do not have the context window:\n%s", a.Name, all.String())
		}
		// The key is only in the environment: the files name the variable.
		for _, f := range s.Files {
			if b, _ := json.Marshal(f.Merge); strings.Contains(string(b), srv.Key) {
				t.Errorf("the file ~/%s of %s has the key", f.Path, a.Name)
			}
		}
		srv.Context = 0
		s, _ = a.ModelSettings(srv)
		b, _ := json.Marshal(s)
		if strings.Contains(string(b), "ontextWindow") || strings.Contains(string(b), "CONTEXT_") || strings.Contains(string(b), `"limit"`) {
			t.Errorf("%s: a window that is not known is in the settings: %s", a.Name, b)
		}
	}
	if want := []string{"claude", "codex", "copilot", "goose", "opencode", "pi"}; !slices.Equal(names, want) {
		t.Errorf("the agents with a model adapter are %q; want %q", names, want)
	}
}

// A sandbox with a model server gets no credential and no host of the model
// providers, but keeps the other services and the hosts of the user.
func TestWithModelServer(t *testing.T) {
	for _, a := range Builtin() {
		m := a.WithModelServer()
		if len(m.Rules) != 0 && !(a.Name == "copilot" && slices.Equal(m.Rules, sharedRules)) {
			t.Errorf("%s keeps the rules %q", a.Name, m.Rules)
		}
		for _, s := range modelServices {
			if slices.Contains(m.Services, s) {
				t.Errorf("%s keeps the service %s", a.Name, s)
			}
		}
		if slices.Contains(a.Services, "github") && !slices.Contains(m.Services, "github") {
			t.Errorf("%s has no github service", a.Name)
		}
	}
	a := lookupAgent(t, "codex")
	a.Rules = append(a.Rules, "registry.example.com:443")
	a.Services = append(a.Services, "aws")
	m := a.WithModelServer()
	if !slices.Equal(m.Rules, []string{"registry.example.com:443"}) || !slices.Equal(m.Services, []string{"github", "aws"}) {
		t.Errorf("rules %q, services %q", m.Rules, m.Services)
	}
	if !slices.Contains(m.StatePaths, "~/.codex/config.toml") || slices.Contains(lookupAgent(t, "codex").StatePaths, "~/.codex/config.toml") {
		t.Errorf("the state paths are %q", m.StatePaths)
	}
}

func TestWithAsk(t *testing.T) {
	for name, want := range map[string]string{
		"claude":       "claude",
		"codex":        "codex",
		"gemini":       "gemini",
		"copilot":      "env -u COPILOT_ALLOW_ALL copilot --no-auto-update --disable-client-telemetry",
		"opencode":     "env OPENCODE_PERMISSION=" + opencodeAsk + " opencode",
		"kiro":         "kiro-cli chat",
		"docker-agent": "docker-agent run " + DockerAgentFile,
		"antigravity":  "agy",
		"cursor":       "cursor-agent",
		"droid":        "droid",
		"goose":        "env GOOSE_MODE=approve goose session",
		"grok":         "grok",
	} {
		a := lookupAgent(t, name)
		before := strings.Join(a.Command, " ")
		got := a.WithAsk()
		if !a.CanAsk() || strings.Join(got.Command, " ") != want {
			t.Errorf("%s: %q, can ask %v; want %q", name, got.Command, a.CanAsk(), want)
		}
		if !slices.Equal(got.Prompt, a.Prompt) {
			t.Errorf("%s: the prompt command changed: %q", name, got.Prompt)
		}
		if strings.Join(a.Command, " ") != before || strings.Join(lookupAgent(t, name).Command, " ") != before {
			t.Errorf("%s: the adapter changed", name)
		}
	}
	for _, name := range []string{"pi", "shell"} {
		if a := lookupAgent(t, name); a.CanAsk() || !slices.Equal(a.WithAsk().Command, a.Command) {
			t.Errorf("%s: can ask %v, %q", name, a.CanAsk(), a.WithAsk().Command)
		}
	}
	// Each available agent is in one of the two lists above.
	if n := len(Builtin()); n != 14 {
		t.Errorf("%d built-in agents; add the new agent to this test", n)
	}
	if !json.Valid([]byte(opencodeAsk)) {
		t.Error("opencodeAsk is not JSON")
	}
	own := New(Agent{Name: "own", Command: []string{"own", "--yes", "run"}, PermissionFlags: []string{"--yes"}})
	if got := own.WithAsk().Command; !own.CanAsk() || !slices.Equal(got, []string{"own", "run"}) {
		t.Errorf("an agent file with permission flags: %q", got)
	}
	if own.PermissionFlags = nil; own.CanAsk() {
		t.Error("an agent file with no permission flags can ask")
	}
}
