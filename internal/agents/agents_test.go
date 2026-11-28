package agents

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestBuiltin(t *testing.T) {
	all := Builtin()
	names := make([]string, len(all))
	for i, a := range all {
		names[i] = a.Name
	}
	if !sort.StringsAreSorted(names) {
		t.Errorf("not sorted: %v", names)
	}
	want := map[string]int{"claude": 1, "codex": 1, "gemini": 1, "shell": 1, "copilot": 2, "opencode": 2, "kiro": 2}
	if len(all) != len(want) {
		t.Errorf("got %v", names)
	}
	for _, a := range all {
		if want[a.Name] != a.Phase {
			t.Errorf("%s: phase %d, want %d", a.Name, a.Phase, want[a.Name])
		}
		if a.Template == "" {
			t.Errorf("%s: no template", a.Name)
		}
		if len(a.Command) == 0 || a.Description == "" {
			t.Errorf("%s: incomplete adapter %+v", a.Name, a)
		}
	}

	claude, ok := Lookup("claude")
	if !ok {
		t.Fatal("no claude")
	}
	wantClaude := Agent{
		Name:        "claude",
		Description: claude.Description,
		Template:    "ghcr.io/sandpit/claude-code:1",
		Command:     []string{"claude", "--dangerously-skip-permissions"},
		Services:    []string{"anthropic", "aws", "github"},
		Rules:       []string{"api.anthropic.com:443"},
		Env:         map[string]string{"DISABLE_AUTOUPDATER": "1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "IS_SANDBOX": "1"},
		Phase:       1,
		available:   true,
	}
	if !reflect.DeepEqual(claude, wantClaude) {
		t.Errorf("claude = %+v", claude)
	}
	codex, _ := Lookup("codex")
	if codex.Template != "ghcr.io/sandpit/codex:1" || !reflect.DeepEqual(codex.Command, []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}) ||
		!reflect.DeepEqual(codex.Services, []string{"openai", "github"}) || !reflect.DeepEqual(codex.Rules, []string{"api.openai.com:443"}) {
		t.Errorf("codex = %+v", codex)
	}
	gemini, _ := Lookup("gemini")
	if gemini.Template != "ghcr.io/sandpit/gemini:1" || !reflect.DeepEqual(gemini.Command, []string{"gemini", "--yolo"}) ||
		!reflect.DeepEqual(gemini.Services, []string{"google", "github"}) || !reflect.DeepEqual(gemini.Rules, []string{"generativelanguage.googleapis.com:443"}) {
		t.Errorf("gemini = %+v", gemini)
	}
	shell, _ := Lookup("shell")
	if shell.Template != "ghcr.io/sandpit/base:1" || !reflect.DeepEqual(shell.Command, ShellCommand()) ||
		!reflect.DeepEqual(shell.Services, []string{"github"}) || len(shell.Rules) != 0 {
		t.Errorf("shell = %+v", shell)
	}
	copilot, _ := Lookup("copilot")
	wantCopilot := Agent{
		Name:        "copilot",
		Description: copilot.Description,
		Template:    "ghcr.io/sandpit/copilot:1",
		Command:     []string{"copilot", "--yolo", "--no-auto-update", "--disable-client-telemetry"},
		Services:    []string{"github", "copilot"},
		Rules:       []string{"api.github.com:443", "**.githubcopilot.com:443", "copilot-proxy.githubusercontent.com:443"},
		Env:         map[string]string{"COPILOT_ALLOW_ALL": "true", "COPILOT_AUTO_UPDATE": "false", "COPILOT_TELEMETRY_DISABLED": "true"},
		Phase:       2,
		available:   true,
	}
	if !reflect.DeepEqual(copilot, wantCopilot) {
		t.Errorf("copilot = %+v", copilot)
	}
	opencode, _ := Lookup("opencode")
	wantOpencode := Agent{
		Name:        "opencode",
		Description: opencode.Description,
		Template:    "ghcr.io/sandpit/opencode:1",
		Command:     []string{"opencode"},
		Services:    []string{"anthropic", "openai", "google", "aws", "openrouter", "groq", "mistral", "xai", "github"},
		Rules: []string{
			"models.opencode.ai:443", "opencode.ai:443",
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
		},
		Env:       map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"},
		Phase:     2,
		available: true,
	}
	if !reflect.DeepEqual(opencode, wantOpencode) {
		t.Errorf("opencode = %+v", opencode)
	}
	kiro, _ := Lookup("kiro")
	wantKiro := Agent{
		Name:        "kiro",
		Description: kiro.Description,
		Template:    "ghcr.io/sandpit/kiro:1",
		Command:     []string{"kiro-cli", "chat", "--trust-all-tools"},
		Services:    []string{"kiro", "github"},
		Rules: []string{
			"q.us-east-1.amazonaws.com:443", "q.eu-central-1.amazonaws.com:443",
			"runtime.us-east-1.kiro.dev:443", "runtime.eu-central-1.kiro.dev:443",
			"management.us-east-1.kiro.dev:443", "management.eu-central-1.kiro.dev:443",
		},
		Env:       map[string]string{"KIRO_DEFAULT_SETTINGS": "/etc/kiro-cli/defaults.json"},
		Phase:     2,
		available: true,
	}
	if !reflect.DeepEqual(kiro, wantKiro) {
		t.Errorf("kiro = %+v", kiro)
	}
	if b, _ := json.Marshal(shell); !strings.Contains(string(b), `"rules":[]`) {
		t.Errorf("shell JSON = %s", b)
	}
	if _, ok := Lookup("nope"); ok {
		t.Error("Lookup(nope) found an adapter")
	}

	// Callers cannot change the built-in adapters.
	claude.Command[0] = "evil"
	claude.Env["X"] = "1"
	all[0].Rules = append(all[0].Rules[:0], "x")
	again, _ := Lookup("claude")
	if again.Command[0] != "claude" || again.Env["X"] != "" {
		t.Error("Lookup returns shared slices")
	}
	if Builtin()[0].Rules[0] == "x" {
		t.Error("Builtin returns shared slices")
	}
}

func TestWithLabels(t *testing.T) {
	base, _ := Lookup("claude")
	tests := []struct {
		name   string
		labels map[string]string
		check  func(t *testing.T, a Agent)
	}{
		{"none", nil, func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a, base) {
				t.Errorf("changed: %+v", a)
			}
		}},
		{"all", map[string]string{
			"io.sandpit.agent.name":     "other",
			"io.sandpit.agent.command":  `["my-agent", "--fast"]`,
			"io.sandpit.agent.services": `["openai"]`,
			"io.sandpit.agent.rules":    `["example.com:443", "*.example.org"]`,
			"io.sandpit.agent.env":      `{"FOO": "bar", "DISABLE_AUTOUPDATER": "0"}`,
		}, func(t *testing.T, a Agent) {
			if a.Name != "claude" {
				t.Errorf("name changed to %q", a.Name)
			}
			if !reflect.DeepEqual(a.Command, []string{"my-agent", "--fast"}) {
				t.Errorf("command = %q", a.Command)
			}
			if !reflect.DeepEqual(a.Services, []string{"openai"}) {
				t.Errorf("services = %q", a.Services)
			}
			if !reflect.DeepEqual(a.Rules, []string{"example.com:443", "*.example.org"}) {
				t.Errorf("rules = %q", a.Rules)
			}
			if !reflect.DeepEqual(a.Env, map[string]string{"FOO": "bar", "DISABLE_AUTOUPDATER": "0", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "IS_SANDBOX": "1"}) {
				t.Errorf("env = %v", a.Env)
			}
		}},
		{"empty lists", map[string]string{
			"io.sandpit.agent.services": `[]`,
			"io.sandpit.agent.rules":    `[]`,
			"io.sandpit.agent.command":  `[]`,
		}, func(t *testing.T, a Agent) {
			if len(a.Services) != 0 || len(a.Rules) != 0 {
				t.Errorf("services %q rules %q", a.Services, a.Rules)
			}
			if !reflect.DeepEqual(a.Command, base.Command) {
				t.Errorf("empty command was applied: %q", a.Command)
			}
		}},
		{"invalid", map[string]string{
			"io.sandpit.agent.command":  `"claude"`,
			"io.sandpit.agent.services": `["Upper"]`,
			"io.sandpit.agent.rules":    `["bad host"]`,
			"io.sandpit.agent.env":      `{"1BAD": "x"}`,
		}, func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a, base) {
				t.Errorf("invalid labels were applied: %+v", a)
			}
		}},
		{"broken json", map[string]string{
			"io.sandpit.agent.command": `["a"`,
			"io.sandpit.agent.env":     `{"A": 1}`,
			"io.sandpit.agent.rules":   `null`,
		}, func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a, base) {
				t.Errorf("broken labels were applied: %+v", a)
			}
		}},
		{"nul", map[string]string{
			"io.sandpit.agent.command": `["a\u0000b"]`,
			"io.sandpit.agent.env":     `{"A": "x\u0000"}`,
		}, func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a, base) {
				t.Errorf("NUL labels were applied: %+v", a)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := base.WithLabels(tc.labels)
			tc.check(t, got)
		})
	}

	// WithLabels does not change the receiver.
	b := base
	_ = b.WithLabels(map[string]string{"io.sandpit.agent.env": `{"NEW": "1"}`})
	if _, ok := b.Env["NEW"]; ok {
		t.Error("WithLabels changed the receiver")
	}
	// An adapter with no environment gets one.
	codex, _ := Lookup("codex")
	if got := codex.WithLabels(map[string]string{"io.sandpit.agent.env": `{"A": "1"}`}); got.Env["A"] != "1" {
		t.Errorf("env = %v", got.Env)
	}
}

func FuzzWithLabels(f *testing.F) {
	f.Add(`["a","b"]`, `["svc"]`, `["host:443"]`, `{"A":"1"}`)
	f.Add(`[]`, `null`, `[1]`, `{"":""}`)
	f.Add(`["\u0000"]`, `["x y"]`, `["*.a.b"]`, `{"A_B":"x"}`)
	f.Fuzz(func(t *testing.T, cmd, svc, rules, env string) {
		base, _ := Lookup("claude")
		a := base.WithLabels(map[string]string{
			"io.sandpit.agent.command":  cmd,
			"io.sandpit.agent.services": svc,
			"io.sandpit.agent.rules":    rules,
			"io.sandpit.agent.env":      env,
		})
		if len(a.Command) == 0 || a.Command[0] == "" {
			t.Fatalf("empty command from %q", cmd)
		}
		for _, s := range a.Command {
			if strings.ContainsRune(s, 0) {
				t.Fatalf("NUL in command %q", a.Command)
			}
		}
		for _, s := range a.Services {
			if !validService(s) {
				t.Fatalf("invalid service %q", s)
			}
		}
		for _, r := range a.Rules {
			if !validRule(r) {
				t.Fatalf("invalid rule %q", r)
			}
		}
		for k, v := range a.Env {
			if !validEnvName(k) || strings.ContainsRune(v, 0) {
				t.Fatalf("invalid env %q=%q", k, v)
			}
		}
		if again, _ := Lookup("claude"); !reflect.DeepEqual(again, base) {
			t.Fatal("WithLabels changed the built-in adapter")
		}
	})
}
