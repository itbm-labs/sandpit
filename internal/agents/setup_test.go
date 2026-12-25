package agents_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// setupFiles returns the setup files of an agent by path. It checks that
// the guest protocol takes them together with the other files of the agent.
func setupFiles(t *testing.T, agent string, info agents.SetupInfo) map[string]agents.GuestFile {
	t.Helper()
	ag, ok := agents.Lookup(agent)
	if !ok {
		t.Fatalf("no agent %s", agent)
	}
	if info.Command == nil {
		info.Command = ag.Command
	}
	files := ag.SetupFiles(info)
	all := append(slices.Clone(files), ag.MCPFiles("http://mcp.sandpit.internal:8811/mcp", "token")...)
	var guest []guestproto.AgentFile
	for _, f := range all {
		guest = append(guest, guestproto.AgentFile{Path: f.Path, Merge: f.Merge, KeepIfSet: f.KeepIfSet, Marker: f.Marker, Mode: f.Mode,
			Format: f.Format, Under: f.Under, OwnedPrefix: f.OwnedPrefix, Rule: f.Rule, Owned: f.Owned})
	}
	if err := guestproto.ValidateAgentFiles(guest); err != nil {
		t.Errorf("%s: %v", agent, err)
	}
	out := map[string]agents.GuestFile{}
	for _, f := range files {
		if f.Rule == "" && f.Marker == "" {
			t.Errorf("%s: %s has no rule and no marker, so it replaces a value of the user", agent, f.Path)
		}
		out[f.Path] = f
	}
	return out
}

// mergeText returns the merge keys and values as JSON.
func mergeText(f agents.GuestFile) string {
	b, err := json.Marshal(f.Merge)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

func TestSetupClaude(t *testing.T) {
	const key = "sk-ant-sandpit-0123456789abcdefghijABCDEFGHIJ"
	const trust = `"projects":{"/home/me/app":{"hasTrustDialogAccepted":true}}`
	yolo := []string{"claude", "--dangerously-skip-permissions"}
	for _, tc := range []struct {
		name     string
		info     agents.SetupInfo
		state    string
		settings string
	}{
		{"API key", agents.SetupInfo{Command: yolo, Key: key, Env: map[string]string{"ANTHROPIC_API_KEY": key}},
			`{"customApiKeyResponses":{"approved":["LAST20"]},"hasCompletedOnboarding":true,` + trust + `}`,
			`{"skipDangerousModePermissionPrompt":true,"theme":"auto"}`},
		{"login", agents.SetupInfo{Command: yolo, Login: true},
			`{"hasCompletedOnboarding":true,` + trust + `}`, `{"skipDangerousModePermissionPrompt":true,"theme":"auto"}`},
		{"no credential: the login screen stays", agents.SetupInfo{Command: yolo},
			`{` + trust + `}`, `{"skipDangerousModePermissionPrompt":true}`},
		{"key of the user: no approval", agents.SetupInfo{Command: yolo, Key: key, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-ant-real"}},
			`{"hasCompletedOnboarding":true,` + trust + `}`, `{"skipDangerousModePermissionPrompt":true,"theme":"auto"}`},
		{"Bedrock", agents.SetupInfo{Command: yolo, Env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}},
			`{"hasCompletedOnboarding":true,` + trust + `}`, `{"skipDangerousModePermissionPrompt":true,"theme":"auto"}`},
		{"with permission prompts", agents.SetupInfo{Command: []string{"claude"}, Login: true},
			`{"hasCompletedOnboarding":true,` + trust + `}`, `{"theme":"auto"}`},
	} {
		tc.info.Workdir = "/home/me/app"
		files := setupFiles(t, "claude", tc.info)
		want := strings.Replace(tc.state, "LAST20", key[len(key)-20:], 1)
		if got := mergeText(files[".claude.json"]); got != want {
			t.Errorf("%s: .claude.json\n%s\nwant\n%s", tc.name, got, want)
		}
		if got := mergeText(files[".claude/settings.json"]); got != tc.settings {
			t.Errorf("%s: settings.json\n%s\nwant\n%s", tc.name, got, tc.settings)
		}
	}
}

func TestSetupCodex(t *testing.T) {
	const key = "sk-proj-sandpit-0123456789"
	yolo := []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}
	files := setupFiles(t, "codex", agents.SetupInfo{Workdir: "/w", Command: yolo, Key: key})
	auth := files[".codex/auth.json"]
	if got := mergeText(auth); got != `{"OPENAI_API_KEY":"`+key+`","auth_mode":"apikey","last_refresh":null,"tokens":null}` {
		t.Errorf("auth.json: %s", got)
	}
	if auth.Mode != 0o600 || !slices.Equal(auth.Owned, []string{key}) {
		t.Errorf("auth.json: mode %o, owned %q", auth.Mode, auth.Owned)
	}
	if got := mergeText(files[".codex/config.toml"]); got != `{"/w":{"trust_level":"trusted"}}` || files[".codex/config.toml"].Under != "projects" {
		t.Errorf("config.toml: %s", got)
	}
	// With the approvals of Codex on, the trust is a decision of the user:
	// it sets the approval policy.
	files = setupFiles(t, "codex", agents.SetupInfo{Workdir: "/w", Command: []string{"codex"}, Login: true})
	if len(files) != 0 {
		t.Errorf("with approvals and a login: %v", slices.Sorted(maps.Keys(files)))
	}
}

func TestSetupGemini(t *testing.T) {
	auth := func(env map[string]string, login bool) string {
		return mergeText(setupFiles(t, "gemini", agents.SetupInfo{Workdir: "/w", Env: env, Login: login})[".gemini/settings.json"])
	}
	const text = `{"security":{"auth":{"selectedType":"%"}}}`
	for _, tc := range []struct {
		name  string
		env   map[string]string
		login bool
		want  string
	}{
		{"key", map[string]string{"GEMINI_API_KEY": "k"}, false, strings.Replace(text, "%", "gemini-api-key", 1)},
		{"login", nil, true, strings.Replace(text, "%", "oauth-personal", 1)},
		{"no credential", nil, false, "null"},
		{"Vertex AI", map[string]string{"GEMINI_API_KEY": "k", "GOOGLE_GENAI_USE_VERTEXAI": "true"}, false, "null"},
	} {
		if got := auth(tc.env, tc.login); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestSetupKiro(t *testing.T) {
	files := setupFiles(t, "kiro", agents.SetupInfo{Workdir: "/tmp/sp-first-session/ws/kiro"})
	if got := mergeText(files[".kiro/settings/cli.json"]); got != `{"chat.disableTrustAllConfirmation":true}` {
		t.Errorf("cli.json: %s", got)
	}
	// Kiro CLI 3.7.1 made this folder name for this path.
	trust := files[".kiro/workspace-roots/135b5b8b6ecbbd3f/permissions.yaml"]
	if got := mergeText(trust); got != `{"rules":[],"workspaceTrusted":true}` || trust.Rule != guestproto.AgentFileRuleCreate {
		t.Errorf("permissions.yaml: %s, rule %q; files %v", got, trust.Rule, slices.Sorted(maps.Keys(files)))
	}
	files = setupFiles(t, "kiro", agents.SetupInfo{Workdir: "/w", Command: []string{"kiro-cli", "chat"}})
	if _, ok := files[".kiro/settings/cli.json"]; ok {
		t.Error("the warning about all tools has an answer, but the command does not trust all tools")
	}
}

// Each setup file is valid with the most files that a start sends, the log
// shows no value, and an agent with no questions has no files.
func TestSetupFiles(t *testing.T) {
	const key = "sk-placeholder-0123456789-0123456789"
	for _, a := range agents.Builtin() {
		files := a.SetupFiles(agents.SetupInfo{Workdir: "/w", Command: a.Command, Key: key, Login: true,
			Env: map[string]string{"ANTHROPIC_API_KEY": key, "GEMINI_API_KEY": key}})
		if (len(files) > 0) != slices.Contains([]string{"claude", "codex", "gemini", "kiro"}, a.Name) {
			t.Errorf("%s: %d files", a.Name, len(files))
		}
		var buf bytes.Buffer
		for _, f := range files {
			slog.New(slog.NewTextHandler(&buf, nil)).Info("file", "file", f)
		}
		if strings.Contains(buf.String(), key[len(key)-20:]) {
			t.Errorf("%s: the log has a part of the placeholder:\n%s", a.Name, buf.String())
		}
		if a.OAuth != nil && len(files)+3+1 > guestproto.MaxAgentFiles {
			t.Errorf("%s: %d setup files do not go with the login files and the MCP file", a.Name, len(files))
		}
	}
	if files := (agents.Agent{}).SetupFiles(agents.SetupInfo{}); files != nil {
		t.Errorf("no adapter: %v", files)
	}
}

func TestCredentialEnv(t *testing.T) {
	env := map[string]string{"GEMINI_API_KEY": "p", "GOOGLE_API_KEY": "p", "GH_TOKEN": "g"}
	gemini, _ := agents.Lookup("gemini")
	if got := gemini.CredentialEnv(env); !maps.Equal(got, map[string]string{"GEMINI_API_KEY": "p", "GH_TOKEN": "g"}) {
		t.Errorf("gemini: %v", got)
	}
	// A custom secret of the user with the same variable stays.
	own := map[string]string{"GEMINI_API_KEY": "p", "GOOGLE_API_KEY": "custom"}
	if got := gemini.CredentialEnv(own); !maps.Equal(got, own) {
		t.Errorf("a custom secret: %v", got)
	}
	opencode, _ := agents.Lookup("opencode")
	if got := opencode.CredentialEnv(env); !maps.Equal(got, env) {
		t.Errorf("opencode: %v", got)
	}
	if len(env) != 3 {
		t.Error("CredentialEnv changed its argument")
	}
}
