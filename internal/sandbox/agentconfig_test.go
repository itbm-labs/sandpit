package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// configHome gives the manager a home folder of the user with a
// configuration for Claude Code, and returns it.
func configHome(t *testing.T, te *testEnv) string {
	t.Helper()
	home := t.TempDir()
	for rel, text := range map[string]string{
		".claude/CLAUDE.md":              "Use tabs.\n",
		".claude/.credentials.json":      "secret",
		".claude/settings.json":          "secret",
		".claude/skills/review/SKILL.md": "review",
		".claude/commands/ship.md":       "ship",
	} {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	te.mi.userHome = func() (string, error) { return home, nil }
	return home
}

func configMount(s backend.Spec) (backend.Mount, bool) {
	i := slices.IndexFunc(s.Mounts, func(mt backend.Mount) bool { return mt.Destination == guestproto.AgentConfigDir })
	if i < 0 {
		return backend.Mount{}, false
	}
	return s.Mounts[i], true
}

// TestAgentConfig checks the setting: off by default, a new copy at each
// start, and a start that removes the files when it is off again.
func TestAgentConfig(t *testing.T) {
	te := newTestEnv(t)
	home := configHome(t, te)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "x"), Start: true})
	restart := func() backend.Spec {
		t.Helper()
		te.mustOp(te.m.Stop(bg, sb.ID, 0))
		te.mustOp(te.m.Start(bg, sb.ID))
		return te.drv.spec(sb.ID)
	}
	off := func(when string, s backend.Spec) {
		t.Helper()
		c := s.Guest.AgentConfig
		if c == nil || len(c.Files) != 1 || c.Files[0] != (guestproto.AgentConfigFile{Path: ".claude/CLAUDE.md"}) || len(c.Links) != 0 || !slices.Contains(c.Dirs, ".claude/skills") {
			t.Errorf("%s: the guest gets %+v, want only the removal of earlier files", when, c)
		}
		if mt, ok := configMount(s); ok {
			t.Errorf("%s: the sandbox has the mount %+v", when, mt)
		}
		if got := te.get(sb.ID); got.AgentConfig == nil || *got.AgentConfig {
			t.Errorf("%s: AgentConfig is %v", when, got.AgentConfig)
		}
	}
	off("create", te.drv.spec(sb.ID))

	te.setSettings(func(s *config.Settings) { s.AgentConfig = config.AgentConfigShare })
	spec := restart()
	c := spec.Guest.AgentConfig
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(c.Files) != 1 || c.Files[0].Text != "Use tabs.\n" || !slices.Equal(c.Links, []string{".claude/skills/review", ".claude/commands/ship.md"}) {
		t.Errorf("the guest gets %+v", c)
	}
	mt, ok := configMount(spec)
	if !ok || !mt.ReadOnly || mt.Source != filepath.Join(spec.DataDir, "agent-config") {
		t.Errorf("mount %+v, %v", mt, ok)
	}
	if b, err := os.ReadFile(filepath.Join(mt.Source, ".claude/skills/review/SKILL.md")); err != nil || string(b) != "review" {
		t.Errorf("the copy has %q, %v", b, err)
	}
	for _, p := range []string{".credentials.json", "settings.json"} {
		if _, err := os.Lstat(filepath.Join(mt.Source, ".claude", p)); err == nil {
			t.Errorf("the copy has %s", p)
		}
	}
	got := te.get(sb.ID)
	if got.AgentConfig == nil || !*got.AgentConfig || slices.ContainsFunc(got.Mounts, func(mt backend.Mount) bool { return mt.Destination == guestproto.AgentConfigDir }) {
		t.Errorf("AgentConfig %v, mounts %+v", got.AgentConfig, got.Mounts)
	}

	// A change on the host shows at the next start.
	if err := os.WriteFile(filepath.Join(home, ".claude/CLAUDE.md"), []byte("Use spaces.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(home, ".claude/skills")); err != nil {
		t.Fatal(err)
	}
	c = restart().Guest.AgentConfig
	if c.Files[0].Text != "Use spaces.\n" || !slices.Equal(c.Links, []string{".claude/commands/ship.md"}) {
		t.Errorf("after a change on the host, the guest gets %+v", c)
	}

	te.setSettings(func(s *config.Settings) { s.AgentConfig = config.AgentConfigOff })
	off("the setting is off again", restart())
	if _, err := os.Lstat(mt.Source); err == nil {
		t.Error("the copy stays on the host with the setting off")
	}
}

// TestAgentConfigRequest checks the value of one sandbox, which wins over the
// setting, and the sandboxes that cannot have it.
func TestAgentConfigRequest(t *testing.T) {
	te := newTestEnv(t)
	configHome(t, te)
	on, off := true, false
	ws := workspaceDir(t, "x")
	with := te.create(CreateRequest{Agent: "claude", Workspace: ws, Start: true, AgentConfig: &on})
	if c := te.drv.spec(with.ID).Guest.AgentConfig; len(c.Links) != 2 {
		t.Errorf("with the request, the guest gets %+v", c)
	}
	te.setSettings(func(s *config.Settings) { s.AgentConfig = config.AgentConfigShare })
	without := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "y"), Start: true, AgentConfig: &off})
	if c := te.drv.spec(without.ID).Guest.AgentConfig; len(c.Links) != 0 || c.Files[0].Text != "" {
		t.Errorf("with the request off, the guest gets %+v", c)
	}
	shell := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "z"), Start: true})
	if c := te.drv.spec(shell.ID).Guest.AgentConfig; c != nil || *shell.AgentConfig {
		t.Errorf("the shell gets %+v, %v", c, *shell.AgentConfig)
	}

	// The value stays after a new start of the daemon.
	te.setSettings(func(s *config.Settings) { s.AgentConfig = "" })
	te.reopen()
	if got := te.get(with.ID); !*got.AgentConfig {
		t.Error("the sandbox lost its value")
	}
	if got := te.get(without.ID); *got.AgentConfig {
		t.Error("the sandbox lost its value off")
	}

	// A create that finds the sandbox does not change it.
	if again := te.create(CreateRequest{Agent: "claude", Workspace: ws, Start: true, AgentConfig: &on}); again.ID != with.ID {
		t.Errorf("a second create made %s", again.Name)
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Start: true, AgentConfig: &off})
	if e := asError(err, ""); e == nil || e.Code != CodeConflict || !strings.Contains(e.Message, "exists with your configuration of the agent") {
		t.Errorf("another value for the same sandbox: %v", err)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "w"), AgentConfig: &on})
	if e := asError(err, ""); e == nil || e.Code != CodeInvalid || !strings.Contains(e.Message, "the agent shell has no configuration") {
		t.Errorf("shell with the request: %v", err)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "v"), Mounts: []backend.Mount{{Source: t.TempDir(), Destination: guestproto.AgentConfigDir}}})
	if e := asError(err, ""); e == nil || e.Code != CodeInvalid || !strings.Contains(e.Message, "system path") {
		t.Errorf("a mount over the copy: %v", err)
	}
}

// TestAgentConfigWarnings checks the warnings: they tell what the sandbox
// does not get, they go away at a start with no problem, and no file goes to a
// folder of the host.
func TestAgentConfigWarnings(t *testing.T) {
	te := newTestEnv(t)
	home := configHome(t, te)
	te.setSettings(func(s *config.Settings) { s.AgentConfig = config.AgentConfigShare })
	link := filepath.Join(home, ".claude/skills/review/other")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "x"), Start: true, Mounts: []backend.Mount{
		{Source: t.TempDir(), Destination: "~/.claude/commands"},
	}})
	want := []string{
		agentConfigPrefix + "the sandbox does not get these links, because they leave their folder: ~/.claude/skills/review/other.",
		agentConfigPrefix + "the sandbox does not get some of the skills or commands, because their folder in the sandbox is a folder of the host.",
	}
	ours := func() []string {
		return slices.DeleteFunc(slices.Clone(te.get(sb.ID).Warnings), func(w string) bool { return !strings.HasPrefix(w, agentConfigPrefix) })
	}
	if got := ours(); !slices.Equal(got, want) {
		t.Errorf("warnings %q, want %q", got, want)
	}
	c := te.drv.spec(sb.ID).Guest.AgentConfig
	if !slices.Equal(c.Links, []string{".claude/skills/review"}) || slices.Contains(c.Dirs, ".claude/commands") {
		t.Errorf("the guest gets %+v", c)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(home, ".claude/commands")); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	if got := ours(); len(got) != 0 {
		t.Errorf("the warnings stay: %q", got)
	}

	// No home folder: the sandbox starts.
	te.mi.userHome = func() (string, error) { return "", os.ErrNotExist }
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	if got := ours(); len(got) != 1 || !strings.Contains(got[0], "because the copy failed") {
		t.Errorf("warnings %q", got)
	}
}

// TestAgentConfigSandboxLinks checks that a sandbox cannot read other files of
// the user through links in its workspace, when the user has the configuration
// of the agent there. The next start and the start of another sandbox must not
// follow them.
func TestAgentConfigSandboxLinks(t *testing.T) {
	te := newTestEnv(t)
	home := configHome(t, te)
	te.setSettings(func(s *config.Settings) { s.AgentConfig = config.AgentConfigShare })
	dot, client := filepath.Join(home, "work/dotfiles"), filepath.Join(home, "work/client")
	for p, text := range map[string]string{
		filepath.Join(dot, "CLAUDE.md"):              "Mine.",
		filepath.Join(dot, "skills/helper/SKILL.md"): "helper",
		filepath.Join(client, ".env"):                "DB_PASSWORD=x",
		filepath.Join(client, "NOTES.md"):            "private",
		filepath.Join(client, "tool/SKILL.md"):       "private",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	relink := func(p, target string) {
		t.Helper()
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	relink(filepath.Join(home, ".claude/CLAUDE.md"), filepath.Join(dot, "CLAUDE.md"))
	relink(filepath.Join(home, ".claude/skills"), filepath.Join(dot, "skills"))
	sb := te.create(CreateRequest{Agent: "claude", Workspace: dot, Start: true})
	c := te.drv.spec(sb.ID).Guest.AgentConfig
	if c.Files[0].Text != "Mine." || !slices.Contains(c.Links, ".claude/skills/helper") {
		t.Fatalf("the guest gets %+v", c)
	}

	// The program in the sandbox.
	relink(filepath.Join(dot, "CLAUDE.md"), "../client/NOTES.md")
	relink(filepath.Join(dot, "skills/helper"), "../../client/tool")
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	other := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "x"), Start: true})
	for _, id := range []string{sb.ID, other.ID} {
		c := te.drv.spec(id).Guest.AgentConfig
		if c.Files[0].Text != "" || slices.ContainsFunc(c.Links, func(l string) bool { return strings.HasPrefix(l, ".claude/skills") }) {
			t.Errorf("the guest gets %+v", c)
		}
		if w := strings.Join(te.get(id).Warnings, "\n"); !strings.Contains(w, "~/.claude/CLAUDE.md (the link ~/work/dotfiles/CLAUDE.md), ~/.claude/skills/helper (the link ~/work/dotfiles/skills/helper).") {
			t.Errorf("warnings %q", w)
		}
	}

	// A sandbox with the folder of the agent as a mount can make the first
	// link too.
	relink(filepath.Join(home, ".claude/CLAUDE.md"), filepath.Join(client, "NOTES.md"))
	third := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "y"), Start: true, AllowSensitive: true,
		Mounts: []backend.Mount{{Source: filepath.Join(home, ".claude"), Destination: "/mnt/claude"}}})
	if c := te.drv.spec(third.ID).Guest.AgentConfig; c.Files[0].Text != "" {
		t.Errorf("the guest gets %+v", c)
	}
}

// TestAgentConfigScrub checks that a saved template has no configuration of
// the user.
func TestAgentConfigScrub(t *testing.T) {
	s := agentConfigScrub([]string{"/home/agent", "/root"})
	for _, p := range []string{"/home/agent/.claude/CLAUDE.md", "/root/.codex/AGENTS.md", "/home/agent/AGENTS.md"} {
		if !s.Match(p) {
			t.Errorf("the scrubber does not read %s", p)
		}
	}
	if s.Match("/home/agent/project/CLAUDE.md") {
		t.Error("the scrubber reads a file of a project")
	}
	text, err := guestproto.SpliceAgentConfig([]byte("Of the sandbox.\n"), "Private.")
	if err != nil {
		t.Fatal(err)
	}
	if out, drop := s.Scrub("", text); drop || string(out) != "Of the sandbox.\n" {
		t.Errorf("%q, %v", out, drop)
	}
	if text, err = guestproto.SpliceAgentConfig(nil, "Private."); err != nil {
		t.Fatal(err)
	}
	if out, drop := s.Scrub("", text); !drop {
		t.Errorf("a file with only the section stays: %q", out)
	}
	if out, drop := s.Scrub("", []byte("x")); drop || string(out) != "x" {
		t.Errorf("%q, %v", out, drop)
	}
	if !s.DropLink("/home/agent/.claude/skills/a", guestproto.AgentConfigDir+"/.claude/skills/a") || s.DropLink("/x", "/run/other") {
		t.Error("the links are not correct")
	}
	te := newTestEnv(t)
	found := false
	for _, sc := range te.mi.saveScrubbers(bg, &Sandbox{Agent: "claude"}) {
		if _, ok := sc.(agentConfigScrubber); ok {
			found = true
		}
	}
	if !found {
		t.Error("a template save does not use the scrubber")
	}
}
