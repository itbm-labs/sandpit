package sandbox

import (
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// setupOnly returns the setup files of a guest config, by path.
func setupOnly(files []guestproto.AgentFile) map[string]guestproto.AgentFile {
	out := map[string]guestproto.AgentFile{}
	for _, f := range files {
		if f.Rule != "" || (f.Marker != "" && f.Path == ".codex/auth.json") {
			out[f.Path] = f
		}
	}
	return out
}

// A start gives the guest the answers to the first questions of the agent,
// with the placeholder of the sandbox. The setting agent_setup turns them
// off, and the log has no placeholder.
func TestSetupFilesStart(t *testing.T) {
	var buf syncBuffer
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	for _, s := range []string{"anthropic", "openai"} {
		if err := te.sec.Set(secrets.ScopeGlobal, s, []byte("sk-real-value-of-the-user")); err != nil {
			t.Fatal(err)
		}
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	g := te.drv.spec(sb.ID).Guest
	files := setupOnly(g.Files)
	key := g.Env["ANTHROPIC_API_KEY"]
	state := files[".claude.json"]
	if len(key) < 20 || !strings.Contains(string(state.Merge["customApiKeyResponses"]), `"`+key[len(key)-20:]+`"`) {
		t.Errorf("no approval of the placeholder: %s", state.Merge["customApiKeyResponses"])
	}
	if !strings.Contains(string(state.Merge["projects"]), sb.Workdir) || string(state.Merge["hasCompletedOnboarding"]) != "true" {
		t.Errorf(".claude.json: %+v", state)
	}
	if string(files[".claude/settings.json"].Merge["skipDangerousModePermissionPrompt"]) != "true" {
		t.Errorf("settings.json: %+v", files[".claude/settings.json"])
	}

	codex := te.create(CreateRequest{Agent: "codex", Workspace: workspaceDir(t, "cx"), Start: true})
	cg := te.drv.spec(codex.ID).Guest
	auth := setupOnly(cg.Files)[".codex/auth.json"]
	if string(auth.Merge["OPENAI_API_KEY"]) != `"`+cg.Env["OPENAI_API_KEY"]+`"` || cg.Env["OPENAI_API_KEY"] == "" {
		t.Errorf("auth.json: %+v", auth)
	}

	// The template gives a command with permission prompts: see
	// agents.SetupInfo.Command. The arguments of the user count too.
	launch := []string{"claude"}
	if f := te.mi.setupFiles(te.get(sb.ID), launch, g.Env, false); len(f) != 2 || f[1].Merge["skipDangerousModePermissionPrompt"] != nil {
		t.Errorf("with permission prompts: %+v", f)
	}

	te.setSettings(func(s *config.Settings) { s.AgentSetup = map[string]bool{"claude": false} })
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	te.mustOp(te.m.Start(bg, sb.Name))
	if files := setupOnly(te.drv.spec(sb.ID).Guest.Files); len(files) != 0 {
		t.Errorf("agent_setup off: %+v", files)
	}
	for _, s := range []string{key, key[len(key)-20:], cg.Env["OPENAI_API_KEY"], "sk-real"} {
		if strings.Contains(buf.String(), s) {
			t.Error("the log has a placeholder or a secret")
		}
	}
}

// With no secret, the login screen of the agent stays.
func TestSetupFilesNoCredential(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	state := setupOnly(te.drv.spec(sb.ID).Guest.Files)[".claude.json"]
	if state.Merge["hasCompletedOnboarding"] != nil || state.Merge["customApiKeyResponses"] != nil || state.Merge["projects"] == nil {
		t.Errorf(".claude.json: %+v", state)
	}
	codex := te.create(CreateRequest{Agent: "codex", Workspace: workspaceDir(t, "cx"), Start: true})
	if f, ok := setupOnly(te.drv.spec(codex.ID).Guest.Files)[".codex/auth.json"]; ok {
		t.Errorf("auth.json with no secret: %+v", f)
	}
	if f := te.mi.setupFiles(&Sandbox{Agent: "claude", Workdir: "/w", Helper: &HelperInfo{}}, nil, nil, false); f != nil {
		t.Errorf("a helper sandbox: %+v", f)
	}
}

// Gemini CLI gets one variable for its key.
func TestGeminiOneVariable(t *testing.T) {
	sb := &Sandbox{Name: "g", Agent: "gemini"}
	te := newTestEnv(t)
	if err := te.sec.Set(secrets.ScopeGlobal, "google", []byte("AIza-real-value-of-the-user")); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewSandbox("g", []string{"google"})
	if err != nil {
		t.Fatal(err)
	}
	sb.Creds = creds
	env := guestEnv(sb, agentState{}, te.sec, nil, "", false, nil)
	if env["GEMINI_API_KEY"] == "" {
		t.Error("no GEMINI_API_KEY")
	}
	if _, ok := env["GOOGLE_API_KEY"]; ok {
		t.Error("GOOGLE_API_KEY is set too")
	}
	sb.Agent = "opencode"
	if env := guestEnv(sb, agentState{}, te.sec, nil, "", false, nil); env["GOOGLE_API_KEY"] == "" {
		t.Error("opencode has no GOOGLE_API_KEY")
	}
}

// A driver plug-in can boot an older guest agent. The files with a rule go
// to the guest only when its agent can write them.
func TestSetupFilesPlugin(t *testing.T) {
	d := &filesDriver{}
	te := newTestEnv(t, withFilesDriver(d), func(te *testEnv, o *Options) {
		o.Drivers["gvplug"] = d
	})
	start := func(name string, features ...string) {
		t.Helper()
		sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, name), Backend: "gvplug"})
		te.drv.guest(sb.ID).setForward(features, nil)
		te.mustOp(te.m.Start(bg, sb.Name))
		if files := setupOnly(te.drv.spec(sb.ID).Guest.Files); len(files) != 0 {
			t.Errorf("%s: the guest config has the files %+v", name, files)
		}
	}
	all := []string{guestproto.FeatureAgentFiles, guestproto.FeatureAgentFiles2}
	start("old", all...)
	start("new", append(all, guestproto.FeatureAgentFiles3)...)
	deadline := time.Now().Add(5 * time.Second)
	for len(d.pushes()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	// Only the new guest agent gets a call, with the setup files only.
	calls := d.pushes()
	if len(calls) != 1 || len(calls[0]) != 2 || len(setupOnly(calls[0])) != 2 {
		t.Errorf("calls %+v", calls)
	}
}

// Gemini CLI shows an error for an MCP gateway with no servers. Its sandbox
// gets the entry when a server exists, also while it runs. The other agents
// always get the entry.
func TestMCPEntryNeedsServers(t *testing.T) {
	var servers atomic.Bool
	d := &filesDriver{}
	te := newTestEnv(t, withFilesDriver(d), func(te *testEnv, o *Options) {
		o.MCPServers = func(string, string) bool { return servers.Load() }
	})
	te.setSettings(func(s *config.Settings) { s.Agents["gemini"] = s.Agents["claude"] })
	entry := func(files []guestproto.AgentFile) string {
		for _, f := range files {
			if f.Under == "mcpServers" {
				return string(f.Merge[agents.MCPEntryName])
			}
		}
		return "none"
	}
	start := func(agent string) *Sandbox {
		sb := te.create(CreateRequest{Agent: agent, Workspace: workspaceDir(t, agent)})
		te.drv.guest(sb.ID).setForward([]string{guestproto.FeatureAgentFiles, guestproto.FeatureAgentFiles2, guestproto.FeatureAgentFiles3}, nil)
		te.mustOp(te.m.Start(bg, sb.Name))
		return sb
	}
	gemini, claude := start("gemini"), start("claude")
	if e := entry(te.drv.spec(gemini.ID).Guest.Files); e != "null" {
		t.Errorf("gemini with no server: %s", e)
	}
	if e := entry(te.drv.spec(claude.ID).Guest.Files); !strings.Contains(e, `"url"`) {
		t.Errorf("claude with no server: %s", e)
	}
	servers.Store(true)
	te.m.MCPServersChanged("another-sandbox")
	te.m.MCPServersChanged(secrets.ScopeGlobal)
	deadline := time.Now().Add(5 * time.Second)
	for len(d.pushes()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	calls := d.pushes()
	if len(calls) != 1 || !strings.Contains(entry(calls[0]), `"httpUrl"`) {
		t.Errorf("calls after the change: %+v", calls)
	}
}
