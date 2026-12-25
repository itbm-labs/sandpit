package agents

import (
	"path"
	"slices"
	"strings"
	"testing"
)

// TestUserConfig checks the fixed lists: the paths are clean paths in the
// home folder, and no list has a login, a settings file or the state of an
// agent.
func TestUserConfig(t *testing.T) {
	// The folders that hold logins, settings and conversations as a whole.
	private := []string{".", ".claude", ".codex", ".gemini", ".copilot", ".config", ".config/opencode", ".kiro", ".cagent", ".config/cagent", ".agents",
		".gemini/antigravity-cli", ".gemini/config", ".cursor", ".factory", ".config/goose", ".grok", ".pi", ".pi/agent"}
	never := []string{"settings", "config.", "hook", "plugin", "mcp", "history", "session", "auth", "credential", "oauth", "extension", "tool", "projects"}
	for _, ag := range Builtin() {
		uc := ag.UserConfig
		if ag.Name == "shell" {
			if uc != nil {
				t.Error("the shell has a UserConfig")
			}
			continue
		}
		if uc == nil {
			t.Errorf("%s has no UserConfig", ag.Name)
			continue
		}
		if (uc.Target == "") != (len(uc.Instructions) == 0) {
			t.Errorf("%s: the target %q with the instructions %q", ag.Name, uc.Target, uc.Instructions)
		}
		if uc.Target != "" && !slices.Contains(uc.Instructions, uc.Target) {
			t.Errorf("%s: the target %q is not one of its files", ag.Name, uc.Target)
		}
		paths := slices.Clone(uc.Instructions)
		for _, p := range uc.Instructions {
			if path.Ext(p) != ".md" {
				t.Errorf("%s: the instruction file %s is not a Markdown file", ag.Name, p)
			}
		}
		for _, f := range uc.Folders {
			paths = append(paths, f.Path)
			if f.Skills == (len(f.Ext) > 0) {
				t.Errorf("%s: %s must have skills or endings", ag.Name, f.Path)
			}
			for _, e := range f.Ext {
				if !slices.Contains([]string{".md", ".toml"}, e) {
					t.Errorf("%s: %s has the ending %q", ag.Name, f.Path, e)
				}
			}
		}
		seen := map[string]bool{}
		for _, p := range paths {
			if path.IsAbs(p) || path.Clean(p) != p || strings.HasPrefix(p, "..") || seen[p] {
				t.Errorf("%s: the path %q is not a clean path in the home folder, or is in the list two times", ag.Name, p)
			}
			seen[p] = true
			if slices.Contains(private, p) {
				t.Errorf("%s: %s holds private data", ag.Name, p)
			}
			for _, n := range never {
				if strings.Contains(strings.ToLower(path.Base(p)), n) {
					t.Errorf("%s: %s can hold %s", ag.Name, p, n)
				}
			}
			for _, sp := range ag.StatePaths {
				if sp = strings.TrimPrefix(sp, "~/"); p == sp || strings.HasPrefix(p, sp+"/") || strings.HasPrefix(sp, p+"/") {
					t.Errorf("%s: %s is in the state of the agent", ag.Name, p)
				}
			}
		}
	}

	// A caller cannot change the list.
	a, _ := Lookup("claude")
	a.UserConfig.Instructions[0], a.UserConfig.Folders[0].Ext[0] = "x", "x"
	if b, _ := Lookup("claude"); b.UserConfig.Instructions[0] == "x" || b.UserConfig.Folders[0].Ext[0] == "x" {
		t.Error("a caller changed the list")
	}
}

// TestSkillFolder checks the folder that each agent gets the skills of
// Sandpit in. The table in docs/skills.md has the same folders.
func TestSkillFolder(t *testing.T) {
	for agent, want := range map[string]string{
		"claude": ".claude/skills", "codex": ".agents/skills", "gemini": ".gemini/skills", "copilot": ".copilot/skills",
		"opencode": ".config/opencode/skills", "kiro": ".kiro/skills", "docker-agent": ".agents/skills", "shell": "",
		"antigravity": ".gemini/antigravity-cli/skills", "cursor": ".cursor/skills", "droid": ".factory/skills",
		"goose": ".config/goose/skills", "grok": ".grok/skills", "pi": ".pi/agent/skills",
	} {
		ag, ok := Lookup(agent)
		if !ok {
			t.Fatalf("no agent %s", agent)
		}
		if d, ok := SkillFolder(ag); d.Path != want || ok != (want != "") {
			t.Errorf("%s: %+v, %v, want %q", agent, d, ok, want)
		}
	}
}
