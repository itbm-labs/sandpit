package agents

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// mustRef returns the derived name of an official agent template for the
// default base image.
func mustRef(t *testing.T, name string) string {
	t.Helper()
	ref, err := officialtemplates.RefFor(name, "ghcr.io/itbm-labs/sandpit/base:1-docker")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^sandpit\.invalid/` + regexp.QuoteMeta(name) + `:[0-9a-f]{12}$`).MatchString(ref) {
		t.Fatalf("name of %s = %q", name, ref)
	}
	return ref
}

func TestBuiltin(t *testing.T) {
	all := Builtin()
	names := make([]string, len(all))
	for i, a := range all {
		names[i] = a.Name
	}
	if !sort.StringsAreSorted(names) {
		t.Errorf("not sorted: %v", names)
	}
	want := []string{
		"antigravity", "claude", "codex", "copilot", "cursor", "docker-agent", "droid",
		"gemini", "goose", "grok", "kiro", "opencode", "pi", "shell",
	}
	if !slices.Equal(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}
	for _, a := range all {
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
		Name:            "claude",
		ContextFile:     ".claude/CLAUDE.md",
		Description:     claude.Description,
		Template:        mustRef(t, "claude-code"),
		Command:         []string{"claude", "--dangerously-skip-permissions"},
		Prompt:          []string{"claude", "--dangerously-skip-permissions", "-p", PromptPlaceholder},
		Services:        []string{"anthropic", "aws", "github"},
		Rules:           []string{"api.anthropic.com:443", "claude.com:443", "platform.claude.com:443", "console.anthropic.com:443"},
		Env:             claudeEnv(nil),
		OAuth:           &OAuth{Service: "anthropic", Files: claudeFiles},
		PermissionFlags: []string{"--dangerously-skip-permissions"},
		MCP:             claudeMCP,
		Setup:           claudeSetup,
		Resume:          claudeResume,
		UserConfig:      claudeConfig,
		Model:           claudeModel,
		StatePaths: []string{
			"~/.claude/projects", "~/.claude/todos", "~/.claude/shell-snapshots",
			"~/.claude/statsig", "~/.claude/.credentials.json",
		},
		available: true,
	}
	if !sameAgent(claude, wantClaude) {
		t.Errorf("claude = %+v", claude)
	}
	codex, _ := Lookup("codex")
	if codex.Template != mustRef(t, "codex") || !reflect.DeepEqual(codex.Command, []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}) ||
		!reflect.DeepEqual(codex.Services, []string{"openai", "github"}) ||
		!reflect.DeepEqual(codex.Rules, []string{"api.openai.com:443", "auth.openai.com:443", "chatgpt.com:443"}) ||
		!sameAgent(Agent{OAuth: codex.OAuth}, Agent{OAuth: &OAuth{Service: "openai", Files: codexFiles}}) {
		t.Errorf("codex = %+v", codex)
	}
	gemini, _ := Lookup("gemini")
	wantGeminiRules := []string{
		"generativelanguage.googleapis.com:443", "accounts.google.com:443",
		"oauth2.googleapis.com:443", "cloudcode-pa.googleapis.com:443",
	}
	if gemini.Template != mustRef(t, "gemini") || !reflect.DeepEqual(gemini.Command, []string{"gemini", "--yolo"}) ||
		!reflect.DeepEqual(gemini.Services, []string{"google", "github"}) || !reflect.DeepEqual(gemini.Rules, wantGeminiRules) ||
		!sameAgent(Agent{OAuth: gemini.OAuth}, Agent{OAuth: &OAuth{Service: "google", Files: geminiFiles}}) {
		t.Errorf("gemini = %+v", gemini)
	}
	shell, _ := Lookup("shell")
	if shell.Template != "ghcr.io/itbm-labs/sandpit/base:1-docker" || !reflect.DeepEqual(shell.Command, ShellCommand()) ||
		!reflect.DeepEqual(shell.Services, []string{"github"}) || len(shell.Rules) != 0 {
		t.Errorf("shell = %+v", shell)
	}
	copilot, _ := Lookup("copilot")
	wantCopilot := Agent{
		Name:            "copilot",
		ContextFile:     ".copilot/copilot-instructions.md",
		Description:     copilot.Description,
		Template:        mustRef(t, "copilot"),
		Command:         []string{"copilot", "--yolo", "--no-auto-update", "--disable-client-telemetry"},
		Prompt:          []string{"copilot", "--yolo", "--no-auto-update", "--disable-client-telemetry", "-p", PromptPlaceholder},
		Services:        []string{"github", "copilot"},
		Rules:           []string{"api.github.com:443", "**.githubcopilot.com:443", "copilot-proxy.githubusercontent.com:443"},
		Env:             map[string]string{"COPILOT_ALLOW_ALL": "true", "COPILOT_AUTO_UPDATE": "false", "COPILOT_TELEMETRY_DISABLED": "true"},
		PermissionFlags: []string{"--yolo"},
		MCP:             copilotMCP,
		Resume:          copilotResume,
		UserConfig:      copilotConfig,
		Model:           copilotModel,
		Ask:             &AskAdapter{Unset: []string{"COPILOT_ALLOW_ALL"}},
		available:       true,
	}
	if !sameAgent(copilot, wantCopilot) {
		t.Errorf("copilot = %+v", copilot)
	}
	opencode, _ := Lookup("opencode")
	wantOpencode := Agent{
		Name:        "opencode",
		ContextFile: ".config/opencode/AGENTS.md",
		Description: opencode.Description,
		Template:    mustRef(t, "opencode"),
		Command:     []string{"opencode"},
		Prompt:      []string{"opencode", "run", PromptPlaceholder},
		Services:    []string{"anthropic", "openai", "google", "aws", "openrouter", "groq", "mistral", "xai", "github"},
		Rules: []string{
			"models.opencode.ai:443", "opencode.ai:443",
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
		},
		Env:        map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"},
		MCP:        opencodeMCP,
		Resume:     opencodeResume,
		UserConfig: opencodeConfig,
		Model:      opencodeModel,
		Ask:        &AskAdapter{Env: []string{"OPENCODE_PERMISSION=" + opencodeAsk}},
		available:  true,
	}
	if !sameAgent(opencode, wantOpencode) {
		t.Errorf("opencode = %+v", opencode)
	}
	kiro, _ := Lookup("kiro")
	wantKiro := Agent{
		Name:        "kiro",
		ContextFile: ".kiro/steering/sandpit.md",
		Description: kiro.Description,
		Template:    mustRef(t, "kiro"),
		Command:     []string{"kiro-cli", "chat", "--trust-all-tools"},
		Prompt:      []string{"kiro-cli", "chat", "--no-interactive", "--trust-all-tools", PromptPlaceholder},
		Services:    []string{"kiro", "github"},
		Rules: []string{
			"q.us-east-1.amazonaws.com:443", "q.eu-central-1.amazonaws.com:443",
			"runtime.us-east-1.kiro.dev:443", "runtime.eu-central-1.kiro.dev:443",
			"management.us-east-1.kiro.dev:443", "management.eu-central-1.kiro.dev:443",
		},
		Env:             map[string]string{"KIRO_DEFAULT_SETTINGS": "/etc/kiro-cli/defaults.json"},
		PermissionFlags: []string{"--trust-all-tools"},
		MCP:             kiroMCP,
		Setup:           kiroSetup,
		Resume:          kiroResume,
		UserConfig:      kiroConfig,
		available:       true,
	}
	if !sameAgent(kiro, wantKiro) {
		t.Errorf("kiro = %+v", kiro)
	}
	dockerAgent, _ := Lookup("docker-agent")
	wantDockerAgent := Agent{
		Name:        "docker-agent",
		ContextFile: "AGENTS.md",
		Description: dockerAgent.Description,
		Template:    mustRef(t, "docker-agent"),
		Command:     []string{"docker-agent", "run", "--yolo", "/etc/docker-agent/sandpit.yaml"},
		Resume:      dockerAgentResume,
		UserConfig:  dockerAgentConfig,
		Prompt:      []string{"docker-agent", "run", "--exec", "--yolo", "--last", "/etc/docker-agent/sandpit.yaml", PromptPlaceholder},
		Services:    []string{"anthropic", "openai", "google", "aws", "openrouter", "groq", "mistral", "xai", "github"},
		Rules: []string{
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
			"models.dev:443",
		},
		Env: map[string]string{
			"TELEMETRY_ENABLED":                  "false",
			"DOCKER_AGENT_HIDE_TELEMETRY_BANNER": "1",
			"DOCKER_AGENT_NO_TOUR":               "1",
		},
		StatePaths:      []string{"~/.cagent", "~/.config/cagent/mcp-oauth-tokens.enc", "~/.config/cagent/mcp-oauth-keyring"},
		PermissionFlags: []string{"--yolo"},
		available:       true,
	}
	if !sameAgent(dockerAgent, wantDockerAgent) {
		t.Errorf("docker-agent = %+v", dockerAgent)
	}
	providers := []string{"anthropic", "openai", "google", "aws", "openrouter", "groq", "mistral", "xai", "github"}
	providerRules := []string{
		"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
		"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
	}
	for _, w := range []Agent{
		{
			Name:        "antigravity",
			ContextFile: ".gemini/GEMINI.md",
			Command:     []string{"agy", "--dangerously-skip-permissions"},
			Prompt:      []string{"agy", "--dangerously-skip-permissions", "-p", PromptPlaceholder},
			Services:    []string{"google", "github"},
			KeyOnly:     []string{"google"},
			Rules: []string{
				"generativelanguage.googleapis.com:443", "oauth2.googleapis.com:443",
				"cloudcode-pa.googleapis.com:443", "daily-cloudcode-pa.googleapis.com:443",
			},
			Env:             map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "1"},
			PermissionFlags: []string{"--dangerously-skip-permissions"},
			MCP:             antigravityMCP,
			Resume:          antigravityResume,
			UserConfig:      antigravityConfig,
		},
		{
			Name:            "cursor",
			Command:         []string{"cursor-agent", "--force", "--trust", "--approve-mcps"},
			Prompt:          []string{"cursor-agent", "--force", "--trust", "--approve-mcps", "-p", PromptPlaceholder},
			Services:        []string{"cursor", "github"},
			Rules:           []string{"api2.cursor.sh:443"},
			PermissionFlags: []string{"--force", "--trust", "--approve-mcps"},
			MCP:             cursorMCP,
			Resume:          cursorResume,
			UserConfig:      cursorConfig,
		},
		{
			Name:                  "droid",
			ContextFile:           ".factory/AGENTS.md",
			Command:               []string{"droid", "--auto", "high"},
			Prompt:                []string{"droid", "exec", "--skip-permissions-unsafe", PromptPlaceholder},
			Services:              []string{"factory", "github"},
			Rules:                 []string{"api.factory.ai:443"},
			Env:                   map[string]string{"FACTORY_DROID_AUTO_UPDATE_ENABLED": "false"},
			PermissionFlags:       []string{"--auto", "high"},
			PromptPermissionFlags: []string{"--skip-permissions-unsafe"},
			MCP:                   droidMCP,
			Resume:                droidResume,
			UserConfig:            droidConfig,
		},
		{
			Name:        "goose",
			ContextFile: ".config/goose/.goosehints",
			Command:     []string{"goose", "session"},
			Prompt:      []string{"goose", "run", "-t", PromptPlaceholder},
			Services:    providers,
			Rules:       providerRules,
			Env:         map[string]string{"GOOSE_MODE": "auto", "GOOSE_DISABLE_KEYRING": "1", "GOOSE_TELEMETRY_OFF": "1"},
			MCP:         gooseMCP,
			Resume:      gooseResume,
			UserConfig:  gooseConfig,
			Model:       gooseModel,
			Ask:         &AskAdapter{Env: []string{"GOOSE_MODE=approve"}},
		},
		{
			Name:            "grok",
			ContextFile:     ".grok/AGENTS.md",
			Command:         []string{"grok", "--always-approve"},
			Prompt:          []string{"grok", "--always-approve", "-p", PromptPlaceholder},
			Services:        []string{"xai", "github"},
			Rules:           []string{"api.x.ai:443"},
			Env:             map[string]string{"GROK_DISABLE_AUTOUPDATER": "1", "GROK_TELEMETRY_ENABLED": "0", "DISABLE_TELEMETRY": "1"},
			PermissionFlags: []string{"--always-approve"},
			MCP:             grokMCP,
			Resume:          grokResume,
			UserConfig:      grokConfig,
		},
		{
			Name:            "pi",
			ContextFile:     ".pi/agent/AGENTS.md",
			Command:         []string{"pi", "--approve"},
			Prompt:          []string{"pi", "--approve", "-p", PromptPlaceholder},
			Services:        providers,
			Rules:           append([]string{"pi.dev:443"}, providerRules...),
			Env:             map[string]string{"PI_SKIP_VERSION_CHECK": "1"},
			PermissionFlags: []string{"--approve"},
			MCP:             piMCP,
			Resume:          piResume,
			UserConfig:      piConfig,
			Model:           piModel,
			Ask:             &AskAdapter{None: true},
		},
	} {
		got, _ := Lookup(w.Name)
		// Each of these agents keeps a login or secrets in its own files, so
		// it has state paths. TestStatePaths checks their form.
		if len(got.StatePaths) == 0 {
			t.Errorf("%s: no state paths", w.Name)
		}
		w.Description, w.Template, w.StatePaths = got.Description, mustRef(t, w.Name), got.StatePaths
		w.available = true
		if !sameAgent(got, w) {
			t.Errorf("%s = %+v", w.Name, got)
		}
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
	keyOnly, _ := Lookup("antigravity")
	keyOnly.KeyOnly[0] = "x"
	if again, _ := Lookup("antigravity"); again.KeyOnly[0] != "google" {
		t.Error("Lookup returns a shared KeyOnly")
	}
	claude.OAuth.Service = "evil"
	if again, _ := Lookup("claude"); again.OAuth.Service != "anthropic" {
		t.Error("Lookup returns a shared OAuth adapter")
	}
	for _, a := range all {
		if (a.OAuth != nil) != (a.Name == "claude" || a.Name == "codex" || a.Name == "gemini") {
			t.Errorf("%s: OAuth adapter %v", a.Name, a.OAuth)
		}
	}
}

// sameAgent tells if two adapters are equal. reflect.DeepEqual is false
// for two func values that are not nil, so the OAuth adapters compare by
// their service and by the address of their Files function, the MCP
// adapters by their files, the model adapters by their settings, and the
// resume adapters by their commands.
func sameAgent(a, b Agent) bool {
	oa, ob := a.OAuth, b.OAuth
	ma, mb := a.MCPFiles("http://mcp.test:1/mcp", "t"), b.MCPFiles("http://mcp.test:1/mcp", "t")
	if (a.MCP == nil) != (b.MCP == nil) || !reflect.DeepEqual(ma, mb) {
		return false
	}
	server := ModelServer{Name: "m", URL: "http://model.test/v1", Key: "k", Context: 65536}
	sa, _ := a.ModelSettings(server)
	sb, _ := b.ModelSettings(server)
	if (a.Model == nil) != (b.Model == nil) || !reflect.DeepEqual(sa, sb) {
		return false
	}
	if a.Model != nil && (a.Model.API != b.Model.API || !reflect.DeepEqual(a.Model.StatePaths, b.Model.StatePaths)) {
		return false
	}
	if (a.Setup == nil) != (b.Setup == nil) ||
		(a.Setup != nil && reflect.ValueOf(a.Setup.Files).Pointer() != reflect.ValueOf(b.Setup.Files).Pointer()) {
		return false
	}
	a.OAuth, b.OAuth = nil, nil
	a.MCP, b.MCP = nil, nil
	a.Model, b.Model = nil, nil
	a.Setup, b.Setup = nil, nil
	ra, rb := a.Resume, b.Resume
	if (ra == nil) != (rb == nil) || ra != nil && (!reflect.DeepEqual(ra.Args, rb.Args) || !reflect.DeepEqual(ra.Prompt, rb.Prompt)) {
		return false
	}
	a.Resume, b.Resume = nil, nil
	if !reflect.DeepEqual(a, b) || (oa == nil) != (ob == nil) {
		return false
	}
	return oa == nil || (oa.Service == ob.Service && reflect.ValueOf(oa.Files).Pointer() == reflect.ValueOf(ob.Files).Pointer())
}

func TestWithLabels(t *testing.T) {
	base, _ := Lookup("claude")
	tests := []struct {
		name   string
		labels map[string]string
		check  func(t *testing.T, a Agent)
	}{
		{"none", nil, func(t *testing.T, a Agent) {
			if !sameAgent(a, base) {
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
			if !reflect.DeepEqual(a.Env, claudeEnv(map[string]string{"FOO": "bar", "DISABLE_AUTOUPDATER": "0"})) {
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
			if !sameAgent(a, base) {
				t.Errorf("invalid labels were applied: %+v", a)
			}
		}},
		{"broken json", map[string]string{
			"io.sandpit.agent.command": `["a"`,
			"io.sandpit.agent.env":     `{"A": 1}`,
			"io.sandpit.agent.rules":   `null`,
		}, func(t *testing.T, a Agent) {
			if !sameAgent(a, base) {
				t.Errorf("broken labels were applied: %+v", a)
			}
		}},
		{"nul", map[string]string{
			"io.sandpit.agent.command": `["a\u0000b"]`,
			"io.sandpit.agent.env":     `{"A": "x\u0000"}`,
		}, func(t *testing.T, a Agent) {
			if !sameAgent(a, base) {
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
		if again, _ := Lookup("claude"); !sameAgent(again, base) {
			t.Fatal("WithLabels changed the built-in adapter")
		}
	})
}

// TemplateFor gives the name of the official template for the base image
// of the settings, and keeps any other template.
func TestTemplateFor(t *testing.T) {
	base := "registry.example.com/sandpit/base:7"
	for _, name := range []string{
		"claude", "codex", "gemini", "copilot", "opencode", "kiro", "docker-agent",
		"antigravity", "cursor", "droid", "goose", "grok", "pi",
	} {
		a, _ := Lookup(name)
		tmpl, _, ok := officialtemplates.ParseRef(a.Template)
		if !ok {
			t.Fatalf("%s: template %q is not an official name", name, a.Template)
		}
		want, err := officialtemplates.RefFor(tmpl, base)
		if err != nil {
			t.Fatal(err)
		}
		if got := a.TemplateFor(base); got != want || got == a.Template {
			t.Errorf("%s: TemplateFor = %q, want %q", name, got, want)
		}
		for _, b := range []string{"", " ", "docker", "ghcr.io/itbm-labs/sandpit/base:1-docker"} {
			if got := a.TemplateFor(b); got != a.Template {
				t.Errorf("%s: TemplateFor(%q) = %q, want %q", name, b, got, a.Template)
			}
		}
		// A base that is not valid keeps the name of the default base;
		// the settings refuse such a value.
		if got := a.TemplateFor("Bad Base"); got != a.Template {
			t.Errorf("%s: TemplateFor(bad) = %q", name, got)
		}
	}
	shell, _ := Lookup("shell")
	if shell.TemplateFor(base) != base || shell.TemplateFor("") != "ghcr.io/itbm-labs/sandpit/base:1-docker" || shell.TemplateFor("full") != "ghcr.io/itbm-labs/sandpit/base:1" {
		t.Errorf("shell: TemplateFor = %q, %q", shell.TemplateFor(base), shell.TemplateFor(""))
	}
	custom := Agent{Name: "claude", Template: "registry.example.com/team/claude:1"}
	if custom.TemplateFor(base) != custom.Template {
		t.Errorf("custom: TemplateFor = %q", custom.TemplateFor(base))
	}
	old := Agent{Name: "claude", Template: "sandpit.invalid/claude-code:0123456789ab"}
	if old.TemplateFor(base) != old.Template {
		t.Errorf("old name: TemplateFor = %q", old.TemplateFor(base))
	}
}

// Each state path is absolute or starts with "~/", and is clean. The
// credential files of the OAuth adapters are state paths, so that a
// template save leaves them out. Lookup returns a copy.
func TestStatePaths(t *testing.T) {
	for _, a := range Builtin() {
		for _, p := range a.StatePaths {
			rest, home := strings.CutPrefix(p, "~/")
			if !home && !strings.HasPrefix(p, "/") {
				t.Errorf("%s: state path %q is not absolute and does not start with ~/", a.Name, p)
				continue
			}
			if home && (rest == "" || path.Clean(rest) != rest || strings.HasPrefix(rest, "../") || rest == "..") {
				t.Errorf("%s: state path %q is not clean", a.Name, p)
			}
			if !home && (p == "/" || path.Clean(p) != p) {
				t.Errorf("%s: state path %q is not clean", a.Name, p)
			}
		}
	}
	for _, c := range []struct{ name, want string }{
		{"claude", "~/.claude/.credentials.json"},
		{"codex", "~/.codex/auth.json"},
		{"gemini", "~/.gemini/oauth_creds.json"},
		// The account of the Google login, which the adapter writes.
		{"gemini", "~/.gemini/google_accounts.json"},
	} {
		a, _ := Lookup(c.name)
		if !slices.Contains(a.StatePaths, c.want) {
			t.Errorf("%s: state paths %q, want %q in them", c.name, a.StatePaths, c.want)
		}
	}
	a, _ := Lookup("claude")
	a.StatePaths[0] = "/changed"
	if again, _ := Lookup("claude"); again.StatePaths[0] == "/changed" {
		t.Error("Lookup did not copy the state paths")
	}
}

// Docker Agent has no MCP adapter. The official template has the agent file
// DockerAgentFile with the toolset MCPEntryName, and the toolset reads the
// two MCP variables of the guest. This test checks the file in the place of
// a golden file.
func TestDockerAgentFile(t *testing.T) {
	a, ok := Lookup("docker-agent")
	if !ok {
		t.Fatal("no docker-agent")
	}
	if a.MCP != nil || a.MCPFiles("http://mcp.test:1/mcp", "t") != nil || a.MCPRemovalFiles("http://mcp.test:1/mcp") != nil {
		t.Error("docker-agent has an MCP adapter")
	}
	if !slices.Contains(a.Command, DockerAgentFile) || !slices.Contains(a.Prompt, DockerAgentFile) {
		t.Errorf("the commands do not run %s: %q, %q", DockerAgentFile, a.Command, a.Prompt)
	}
	tp, ok := officialtemplates.ForAgent("docker-agent")
	if !ok {
		t.Fatal("no official template for docker-agent")
	}
	l, err := tp.Layer(officialtemplates.Platform{Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Files) != 1 || l.Files[0].Path != DockerAgentFile || l.Files[0].Mode != 0o644 {
		t.Fatalf("the template has the files %+v, want only %s with mode 0644", l.Files, DockerAgentFile)
	}
	var file struct {
		Agents map[string]struct {
			Toolsets []map[string]any `yaml:"toolsets"`
		} `yaml:"agents"`
	}
	if err := yaml.Unmarshal(l.Files[0].Data, &file); err != nil {
		t.Fatal(err)
	}
	var mcp []map[string]any
	for _, ts := range file.Agents["root"].Toolsets {
		if ts["type"] == "mcp" {
			mcp = append(mcp, ts)
		}
	}
	want := []map[string]any{{
		"type": "mcp",
		"name": MCPEntryName,
		// The gateway has a private address. Without this field, Docker
		// Agent does not connect to it.
		"allow_private_ips": true,
		"remote": map[string]any{
			"url":            "${env." + GuestEnvMCPURL + "}",
			"transport_type": "streamable",
			"headers":        map[string]any{"Authorization": "Bearer ${env." + GuestEnvMCPToken + "}"},
		},
	}}
	if len(file.Agents) != 1 || !reflect.DeepEqual(mcp, want) {
		t.Errorf("the MCP toolsets of the agent file are %+v, want %+v", mcp, want)
	}

	fl, err := tp.Files()
	if err != nil {
		t.Fatal(err)
	}
	df := string(fl[tp.Dockerfile()])
	for _, want := range []string{
		"COPY --chmod=0644 sandpit.yaml " + DockerAgentFile,
		"file=" + DockerAgentFile + ";",
		"RUN --network=none ",
		"grep -qF 'name: " + MCPEntryName + "' \"${tmp}/sandpit.yaml\"",
		"grep -qx '      allow_private_ips: true' \"${tmp}/sandpit.yaml\"",
		"grep -qF 'url: ${env." + GuestEnvMCPURL + "}' \"${tmp}/sandpit.yaml\"",
		"grep -qF 'Authorization: Bearer ${env." + GuestEnvMCPToken + "}' \"${tmp}/sandpit.yaml\"",
	} {
		if !strings.Contains(df, want) {
			t.Errorf("the Dockerfile has no %q", want)
		}
	}
	// The file holds no token: the guest token is only in the variable.
	if strings.Contains(df, "MCP_SENTINEL_TOKEN_NAME=") || strings.Contains(df, "ENV MCP_") {
		t.Error("the Dockerfile sets an MCP variable")
	}
}

// claudeEnv returns the variables of the claude adapter with those of more.
// A template of an older version has only the first two in its label, so the
// other ones must come from the adapter.
func claudeEnv(more map[string]string) map[string]string {
	env := map[string]string{
		"DISABLE_AUTOUPDATER":                                  "1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":             "1",
		"CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL": "1",
		"CLAUDE_CODE_PLUGIN_PREFER_HTTPS":                      "1",
		"ENABLE_CLAUDEAI_MCP_SERVERS":                          "false",
		"IS_SANDBOX":                                           "1",
	}
	maps.Copy(env, more)
	return env
}

// The arguments of a run of the shell agent go to the shell:
// sandpit run shell -- -c 'make test'.
func TestShellCommandArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the command is for the guest")
	}
	cmd := append(ShellCommand(), "-c", `printf '%s|' "$0" "$@"`, "name", "a b", "$c")
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	out, err := c.Output()
	if err != nil || !strings.HasSuffix(string(out), "name|a b|$c|") {
		t.Errorf("%q: got %q, %v", cmd, out, err)
	}
}
