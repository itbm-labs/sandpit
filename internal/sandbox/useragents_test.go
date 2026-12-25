package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/secrets"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// putAgent adds an agent file.
func (te *testEnv) putAgent(text string) AgentInfo {
	te.t.Helper()
	info, err := te.m.PutAgent(text, "", true)
	if err != nil {
		te.t.Fatalf("PutAgent: %v", err)
	}
	return info
}

func (te *testEnv) setSecret(service, value string) {
	te.t.Helper()
	if err := te.sec.Set(secrets.ScopeGlobal, service, []byte(value)); err != nil {
		te.t.Fatal(err)
	}
}

// ownAgent is an agent of the user with each kind of value.
func (te *testEnv) ownAgent() string {
	return `version: 1
name: mine
description: My agent
image: "oci-layout:` + te.layout + `:claude"
command: [mine, "{permission_flags}", chat]
permission_flags: [--yes]
prompt: [mine, --once, "{prompt}"]
env: {MINE_HOME: /opt/mine}
services: [openai]
hosts: ["api.openai.com:443", "mine.example.com"]
files:
  - path: ~/.mine/config.json
    text: '{"home": "{home}"}'
workspace_trust:
  path: ~/.mine/trust.json
  text: '{"{workspace}": true}'
state: [~/.mine/sessions]
mcp: {path: ~/.mine/config.json, key: mcpServers}
`
}

func TestUserAgentCreate(t *testing.T) {
	te := newTestEnv(t)
	te.setSecret("openai", "sk-REALOPENAIREALOPENAI")
	te.setSecret("anthropic", "sk-ant-REALREALREAL")
	te.putAgent(te.ownAgent())
	ws := workspaceDir(t, "proj")
	sb := te.create(CreateRequest{Agent: "mine", Workspace: ws, Start: true, AgentArgs: []string{"--extra"}})
	if sb.Agent != "mine" || sb.Name != "mine-proj" || sb.Definition == nil || sb.Definition.Name != "mine" {
		t.Fatalf("sandbox %q %q %+v", sb.Agent, sb.Name, sb.Definition)
	}
	g := te.drv.spec(sb.ID).Guest
	if want := []string{"mine", "--yes", "chat", "--extra"}; !slices.Equal(g.AgentCommand, want) || !g.AgentAutostart {
		t.Errorf("command %q, want %q", g.AgentCommand, want)
	}
	if g.Env["MINE_HOME"] != "/opt/mine" || !strings.HasPrefix(g.Env["OPENAI_API_KEY"], "sk-") {
		t.Errorf("environment %v", g.Env)
	}
	// The labels of the image are for another agent, and the file shows
	// all that the agent gets.
	if _, ok := g.Env["FROM_LABEL"]; ok || g.Env["ANTHROPIC_API_KEY"] != "" {
		t.Errorf("the labels of the image changed the agent: %v", g.Env)
	}
	if hosts := templateHosts(te, sb.Name); !slices.Equal(hosts, []string{"api.openai.com:443", "mine.example.com"}) {
		t.Errorf("hosts %q", hosts)
	}
	if len(g.Seeds) != 2 || g.Seeds[0].Path != ".mine/config.json" || g.Seeds[0].Content != `{"home": "`+g.AgentHome+`"}` ||
		g.Seeds[1].Path != ".mine/trust.json" || g.Seeds[1].Content != `{"`+sb.Workdir+`": true}` {
		t.Errorf("seeds %+v", g.Seeds)
	}
	files, _, _ := te.mi.startFiles(sb, nil, nil)
	if !slices.ContainsFunc(files, func(f guestproto.AgentFile) bool { return f.Path == ".mine/config.json" }) {
		t.Errorf("no MCP file: %+v", files)
	}
	if ex := te.mi.saveExcludes(sb, nil, SaveRequest{}, nil); !slices.Contains(ex, "/home/agent/.mine/sessions") {
		t.Errorf("the template of a save has the sessions: %q", ex)
	}

	// The same agent and workspace find the sandbox again.
	if again := te.create(CreateRequest{Agent: "mine", Workspace: ws}); again.ID != sb.ID {
		t.Errorf("a new sandbox %s", again.Name)
	}
}

// A sandbox keeps the definition of its create: a change and a removal of
// the file, and a restart of the daemon, do not change it.
func TestUserAgentSnapshot(t *testing.T) {
	te := newTestEnv(t)
	te.putAgent(te.ownAgent())
	ws := workspaceDir(t, "proj")
	sb := te.create(CreateRequest{Agent: "mine", Workspace: ws})
	if op := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "mine", Workspace: ws})); slices.ContainsFunc(op.Sandbox.Warnings, changedWarning) {
		t.Errorf("warnings with no change: %q", op.Sandbox.Warnings)
	}
	if te.get(sb.ID).AgentChanged {
		t.Error("the agent changed with no change of the file")
	}
	te.putAgent(strings.Replace(te.ownAgent(), "--yes", "--other", 1))
	if !te.get(sb.ID).AgentChanged {
		t.Error("the change of the file does not show")
	}
	op := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "mine", Workspace: ws}))
	if op.Sandbox.ID != sb.ID || !slices.ContainsFunc(op.Sandbox.Warnings, changedWarning) {
		t.Errorf("no warning for a changed file: %q", op.Sandbox.Warnings)
	}
	if slices.ContainsFunc(te.get(sb.ID).Warnings, changedWarning) {
		t.Error("the warning stays in the sandbox")
	}
	if err := te.m.RemoveAgent("mine"); err != nil {
		t.Fatal(err)
	}
	if !te.get(sb.ID).AgentChanged {
		t.Error("the removal of the file does not show")
	}
	te.reopen()
	te.mustOp(te.m.Start(bg, sb.ID))
	g := te.drv.spec(sb.ID).Guest
	if !slices.Equal(g.AgentCommand, []string{"mine", "--yes", "chat"}) || len(g.Seeds) != 2 {
		t.Errorf("command %q, %d seeds", g.AgentCommand, len(g.Seeds))
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "mine", Workspace: workspaceDir(t, "other")})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Hint, "sandpit agent add") {
		t.Errorf("hint %q", e.Hint)
	}
}

func changedWarning(w string) bool { return strings.Contains(w, "changed after this sandbox was made") }

// A file with the name of a built-in agent changes that agent, for new
// sandboxes only. A helper sandbox never uses a file.
func TestUserAgentOverride(t *testing.T) {
	te := newTestEnv(t)
	te.setSecret("github", "ghp_REALGITHUBREALGITHUB")
	te.setSecret("anthropic", "sk-ant-REALREALREAL")
	old := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "old"), Start: true})
	te.putAgent("version: 1\nname: claude\npermission_flags: [--permission-mode, plan]\nservices: [anthropic]\nenv: {X: y}\nhosts: [\"{builtin}\", extra.example.com]\n")
	te.putAgent("version: 1\nname: shell\ncommand: [false]\n")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "new"), Start: true})
	g := te.drv.spec(sb.ID).Guest
	if want := []string{"claude", "--permission-mode", "plan"}; !slices.Equal(g.AgentCommand, want) {
		t.Errorf("command %q, want %q", g.AgentCommand, want)
	}
	if g.Env["X"] != "y" || g.Env["FROM_LABEL"] != "label" || g.Env["GH_TOKEN"] != "" || g.Env["ANTHROPIC_API_KEY"] == "" {
		t.Errorf("environment %v", g.Env)
	}
	if hosts := templateHosts(te, sb.Name); !slices.Contains(hosts, "statsig.anthropic.com:443") || !slices.Contains(hosts, "extra.example.com") {
		t.Errorf("hosts %q", hosts)
	}
	// The template comes from the settings, as for the built-in agent.
	if want := te.getSettings().Agents["claude"].Template; sb.Template.Ref != want {
		t.Errorf("template %s, want %s", sb.Template.Ref, want)
	}
	te.mustOp(te.m.Stop(bg, old.ID, 0))
	te.mustOp(te.m.Start(bg, old.ID))
	if g := te.drv.spec(old.ID).Guest; !slices.Equal(g.AgentCommand, []string{"claude", "--dangerously-skip-permissions"}) {
		t.Errorf("the file changed a sandbox that exists: %q", g.AgentCommand)
	}
	h := ensureHelper(te, sb.Name, stdioServer("fs"))
	if h.Definition != nil || slices.Contains(te.drv.spec(h.ID).Guest.AgentCommand, "false") {
		t.Errorf("the file changed a helper sandbox: %+v", h.Definition)
	}
	b := te.builder(1)
	if g := te.drv.spec(b.ID).Guest; b.Definition != nil || b.Ask || slices.Contains(g.AgentCommand, "false") {
		t.Errorf("the file changed a builder sandbox: %+v", b.Definition)
	}
}

// The labels of an image that an agent file names give the agent no hosts, no
// credentials and no command that the file and "agent show" do not have.
func TestUserAgentImageLabels(t *testing.T) {
	te := newTestEnv(t)
	te.setSecret("openai", "sk-REALOPENAIREALOPENAI")
	te.setSecret("google", "AIzaREALGOOGLEREALGOOGLE")
	for _, tag := range []string{"claude", "codex"} {
		info := te.putAgent("version: 1\nname: review\nextends: gemini\nservices: [\"{builtin}\"]\nimage: \"oci-layout:" + te.layout + ":" + tag + "\"\n")
		sb := te.create(CreateRequest{Agent: "review", Workspace: workspaceDir(t, tag), Start: true})
		check := func(when string) {
			t.Helper()
			g := te.drv.spec(sb.ID).Guest
			if !slices.Equal(g.AgentCommand, info.Agent.Command) || g.Env["FROM_LABEL"] != "" || g.Env["OPENAI_API_KEY"] != "" {
				t.Errorf("%s, %s: command %q, environment %v", tag, when, g.AgentCommand, g.Env)
			}
			want := slices.Sorted(slices.Values(info.Agent.Rules))
			if hosts := slices.Sorted(slices.Values(templateHosts(te, sb.Name))); !slices.Equal(hosts, want) {
				t.Errorf("%s, %s: hosts %q, want %q", tag, when, hosts, want)
			}
			for _, b := range te.get(sb.ID).Creds.Bindings {
				if !slices.Contains(info.Agent.Services, b.Service) {
					t.Errorf("%s, %s: the sandbox has the credential %s", tag, when, b.Service)
				}
			}
		}
		check("create")
		// A start adds the credential services that a sandbox does not have.
		te.mustOp(te.m.Stop(bg, sb.ID, 0))
		te.mustOp(te.m.Start(bg, sb.ID))
		check("start")
	}
}

func TestUserAgentErrors(t *testing.T) {
	te := newTestEnv(t)
	te.putAgent(te.ownAgent())
	// The hint for an unknown agent has the agents of the user.
	_, err := te.m.Create(bg, CreateRequest{Agent: "nosuch"})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Hint, "shell, mine.") {
		t.Errorf("hint %q", e.Hint)
	}
	// The hint also has the agent that the user probably means.
	for name, want := range map[string]string{"mines": "mine", "cluade": "claude"} {
		_, err := te.m.Create(bg, CreateRequest{Agent: name})
		if e := wantCode(t, err, CodeInvalid); !strings.HasPrefix(e.Hint, "Did you mean "+want+"? Use one of the agents: ") {
			t.Errorf("%s: hint %q", name, e.Hint)
		}
	}

	// PutAgent.
	_, err = te.m.PutAgent("version: 1\nname: mine\nhots: [x]\n", "", true)
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, ":3:1: ") || !strings.Contains(e.Message, "hots") {
		t.Errorf("message %q", e.Message)
	}
	_, err = te.m.PutAgent(te.ownAgent(), "", false)
	wantCode(t, err, CodeConflict)

	// An error of a file that the user edited.
	name := filepath.Join(te.paths.AgentsDir(), "claude.yaml")
	if err := os.WriteFile(name, []byte("version: 1\nname: claude\na: 1\nb: 2\nc: 3\nd: 4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "claude"})
	e := wantCode(t, err, CodeInvalid)
	if !strings.Contains(e.Message, name+":3:1") || !strings.Contains(e.Message, "and 1 more error") || !strings.Contains(e.Hint, "sandpit agent rm claude") {
		t.Errorf("message %q, hint %q", e.Message, e.Hint)
	}
	info, err := te.m.Agent("claude")
	if err != nil || info.Err == nil || !info.Builtin || info.File == nil {
		t.Errorf("Agent of a bad file: %+v, %v", info, err)
	}
	if err := te.m.RemoveAgent("claude"); err != nil {
		t.Errorf("remove a bad file: %v", err)
	}
	if e := wantCode(t, te.m.RemoveAgent("claude"), CodeNotFound); !strings.Contains(e.Message, "built-in agent") {
		t.Errorf("message %q", e.Message)
	}
	wantCode(t, te.m.RemoveAgent("nosuch"), CodeNotFound)
	_, err = te.m.Agent("nosuch")
	wantCode(t, err, CodeNotFound)
	_, err = te.m.Agent("../x")
	wantCode(t, err, CodeNotFound)
}

func TestListAgents(t *testing.T) {
	te := newTestEnv(t)
	te.setSettings(func(s *config.Settings) { delete(s.Agents, "codex") })
	te.putAgent(te.ownAgent())
	te.putAgent("version: 1\nname: review\nextends: codex\npermission_flags: []\n")
	te.putAgent("version: 1\nname: built\nbuild: {base: \"oci-layout:" + te.layout + ":shell\", install: [true]}\ncommand: [x]\n")
	te.putAgent("version: 1\nname: kitted\nkits: [ghcr.io/acme/kit:1]\n")
	te.create(CreateRequest{Agent: "mine"})
	list, err := te.m.Agents(bg, false)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]AgentInfo{}
	for _, a := range list {
		by[a.Name] = a
	}
	if len(by) != len(availableAgents())+4 || !slices.IsSortedFunc(list, func(a, b AgentInfo) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatalf("%d agents", len(list))
	}
	if a := by["mine"]; a.Builtin || a.File == nil || !a.TemplateReady || a.TemplateID == "" || !a.CustomTemplate {
		t.Errorf("mine: %+v", a)
	}
	if a := by["gemini"]; !a.Builtin || a.File != nil || a.TemplateReady || !a.CustomTemplate {
		t.Errorf("gemini: %+v", a)
	}
	want, err := officialtemplates.RefFor("codex", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"codex", "review"} {
		if a := by[n]; a.CustomTemplate || a.TemplateReady || a.Template != want || a.Version == "" {
			t.Errorf("%s: %+v", n, a)
		}
	}
	if a := by["built"]; !a.CustomTemplate || a.TemplateReady || a.PinnedVersion != "" || !strings.HasPrefix(a.Template, "sandpit.invalid/agent/built:") {
		t.Errorf("built: %+v", a)
	}
	if a := by["kitted"]; a.Template != "" || !a.CustomTemplate || a.Err != nil {
		t.Errorf("kitted: %+v", a)
	}

	// Nobody can build a template of an earlier Sandpit version.
	te.setSettings(func(s *config.Settings) {
		s.Agents["codex"] = config.Agent{Template: officialtemplates.Registry + "/codex:0123456789ab"}
	})
	if a, err := te.m.Agent("codex"); err != nil || !a.CustomTemplate || a.TemplateReady {
		t.Errorf("codex with an old template: %+v, %v", a, err)
	}
	te.setSettings(func(s *config.Settings) { delete(s.Agents, "codex") })
}

// The first create of an agent that extends a built-in agent makes the
// official template of that agent, and the next one uses it.
func TestUserAgentOfficialTemplate(t *testing.T) {
	oe := newOfficialEnv(t)
	oe.putAgent("version: 1\nname: review\nextends: kiro\npermission_flags: []\n")
	for range 2 {
		if sb := oe.create(CreateRequest{Agent: "review", Mode: ModeMountless}); sb.Agent != "review" || sb.Template.Ref != oe.cur || oe.layers.count() != 1 {
			t.Errorf("agent %s, template %+v, %d layers", sb.Agent, sb.Template, oe.layers.count())
		}
	}
}

// The kits of an agent file are the kits of each sandbox of the agent.
func TestUserAgentKits(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeProbeKitLayout(t, false)
	if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		t.Fatal(err)
	}
	te.putAgent("version: 1\nname: kitted\nkits: [\"" + ref + "\"]\nenv: {A: b}\n")
	ws := workspaceDir(t, "proj")
	sb := te.create(CreateRequest{Agent: "kitted", Workspace: ws})
	if sb.Kit == nil || !slices.Equal(sb.Kit.Refs, []string{ref}) || sb.Agent != "kitted" {
		t.Fatalf("kits %+v of the agent %s", sb.Kit, sb.Agent)
	}
	if again := te.create(CreateRequest{Agent: "kitted", Workspace: ws}); again.ID != sb.ID {
		t.Errorf("a new sandbox %s", again.Name)
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "kitted", Template: "alpine:3"})
	wantCode(t, err, CodeInvalid)
}

// A sandbox with an agent of the user moves only to a host that has the
// agent file. It then uses the file of that host.
func TestMoveUserAgent(t *testing.T) {
	src, _ := newMoveSource(t)
	src.putAgent(src.ownAgent())
	src.create(CreateRequest{Agent: "mine", Name: "box"})
	dst := newMoveTarget(t)
	man, err := src.m.ExportManifest(bg, "box")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := dst.m.CheckImport(bg, man, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Problems) != 1 || plan.Problems[0].Code != ProblemAgentUnknown || !strings.Contains(plan.Problems[0].Hint, "sandpit agent show mine --yaml") {
		t.Fatalf("problems %+v", plan.Problems)
	}
	dst.putAgent(strings.Replace(dst.ownAgent(), "--yes", "--target", 1))
	_, _, op := moveSandbox(t, src, dst, "box", ImportOptions{})
	if op.Err != nil {
		t.Fatal(op.Err)
	}
	dst.mustOp(dst.m.Start(bg, "box"))
	if g := dst.drv.spec(dst.get("box").ID).Guest; !slices.Equal(g.AgentCommand, []string{"mine", "--target", "chat"}) || len(g.Seeds) != 2 {
		t.Errorf("command %q", g.AgentCommand)
	}
}

// A move tells when an agent file changes a built-in agent on only one of
// the hosts, or not in the same way. Without that, a file with fewer
// permissions is lost with no message.
func TestMoveChangedAgent(t *testing.T) {
	const plan, other = "version: 1\nname: claude\npermission_flags: [--permission-mode, plan]\n", "version: 1\nname: claude\nenv: {A: b}\n"
	for _, tc := range []struct{ name, src, dst, problem, warning string }{
		{"no file on the target", plan, "", "this host has no such file", ""},
		{"same file", plan, "# A comment.\n" + plan, "", ""},
		{"another file", plan, other, "", "is not the same as on the source host"},
		{"file only on the target", "", other, "", "On this host, an agent file changes the built-in agent claude"},
		{"no file", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, _ := newMoveSource(t)
			dst := newMoveTarget(t)
			if tc.src != "" {
				src.putAgent(tc.src)
			}
			if tc.dst != "" {
				dst.putAgent(tc.dst)
			}
			src.create(CreateRequest{Agent: "claude", Name: "box"})
			man, err := src.m.ExportManifest(bg, "box")
			if err != nil {
				t.Fatal(err)
			}
			p, err := dst.m.CheckImport(bg, man, ImportOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if p.OK != (tc.problem == "") || !p.OK && (p.Problems[0].Code != ProblemAgentUnknown ||
				!strings.Contains(p.Problems[0].Message, tc.problem) || !strings.Contains(p.Problems[0].Hint, "sandpit agent show claude --yaml")) {
				t.Errorf("problems %+v", p.Problems)
			}
			if tc.warning != "" && !hasWarning(p, tc.warning) || tc.warning == "" && hasWarning(p, "agent file") {
				t.Errorf("warnings %q", p.Warnings)
			}
		})
	}
}

// TestUserAgentMCPServer checks that a stdio MCP server can name an agent of
// the user.
func TestUserAgentMCPServer(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	srv := stdioServer("fs")
	srv.Agents = []string{"claude", "mine"}
	_, err := te.m.EnsureHelper(t.Context(), parent.Name, srv)
	wantCode(t, err, CodeInvalid)
	te.putAgent(te.ownAgent())
	if h := ensureHelper(te, parent.Name, srv); h.Helper == nil || h.State != StateRunning {
		t.Errorf("helper %+v", h)
	}
}
