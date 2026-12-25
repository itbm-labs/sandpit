//go:build linux

package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// configBlock returns the section of the user with its lines.
func configBlock(text string) string {
	return guestproto.AgentConfigBegin + "\n" + text + guestproto.AgentConfigEnd + "\n"
}

// configAgent makes an agent with a home folder in a test root and a copy of
// the configuration of the user, and returns the home folder and the log.
func configAgent(t *testing.T, c *guestproto.AgentConfig, staged ...string) (*agent, string, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	name, uid, gid := agentUserForTest()
	writeTestFile(t, filepath.Join(root, "etc/passwd"),
		name+":x:"+strconv.Itoa(uid)+":"+strconv.Itoa(gid)+"::/home/agent:/bin/sh\n", 0o644)
	writeTestFile(t, filepath.Join(root, "etc/group"), name+":x:"+strconv.Itoa(gid)+":\n", 0o644)
	for _, s := range staged {
		writeTestFile(t, filepath.Join(root, guestproto.AgentConfigDir, s), "x", 0o644)
	}
	home := filepath.Join(root, "home/agent")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := &agent{sys: sysRoot(root), log: newLogger(&log)}
	a.cfg.AgentUser, a.cfg.AgentHome, a.cfg.AgentConfig = name, "/home/agent", c
	return a, home, &log
}

// TestWriteAgentConfig checks a start with the configuration of the user, a
// second start with another one, and a start with none.
func TestWriteAgentConfig(t *testing.T) {
	_, uid, _ := agentUserForTest()
	dirs := []string{".claude/skills", ".claude/commands"}
	a, home, log := configAgent(t, &guestproto.AgentConfig{
		Files: []guestproto.AgentConfigFile{{Path: ".claude/CLAUDE.md", Text: "Use tabs."}},
		Links: []string{".claude/skills/review", ".claude/skills/own", ".claude/skills/gone", ".claude/commands/ship.md"},
		Dirs:  dirs,
	}, ".claude/skills/review/SKILL.md", ".claude/skills/own/SKILL.md", ".claude/commands/ship.md")
	writeTestFile(t, filepath.Join(home, ".claude/skills/own/SKILL.md"), "of the sandbox", 0o644)
	if os.Geteuid() == 0 {
		for _, d := range []string{"", ".claude", ".claude/skills", ".claude/skills/own"} {
			if err := os.Chown(filepath.Join(home, d), uid, uid); err != nil {
				t.Fatal(err)
			}
		}
	}

	a.writeAgentConfig()
	checkTestFile(t, filepath.Join(home, ".claude/CLAUDE.md"), configBlock("Use tabs.\n"), 0o644, uid)
	link := func(rel string) string {
		s, _ := os.Readlink(filepath.Join(home, rel))
		return s
	}
	for _, l := range []string{".claude/skills/review", ".claude/commands/ship.md"} {
		if got := link(l); got != guestproto.AgentConfigDir+"/"+l {
			t.Errorf("%s is a link to %q", l, got)
		}
	}
	if got := readTestFile(t, filepath.Join(home, ".claude/skills/own/SKILL.md")); got != "of the sandbox" {
		t.Errorf("the skill of the sandbox is now %q", got)
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude/skills/gone")); err == nil {
		t.Error("the guest agent made a link to an item with no copy")
	}
	for _, want := range []string{"~/.claude/skills/own: the sandbox has its own item", "~/.claude/skills/gone: the sandbox has no copy", "linked 2 items"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log has no %q:\n%s", want, log)
		}
	}

	// The user removed a skill, changed the instructions, and the agent
	// wrote its own text and a link of its own.
	writeTestFile(t, filepath.Join(home, ".claude/CLAUDE.md"), "Mine.\n\n"+configBlock("Use tabs.\n"), 0o644)
	if err := os.Symlink("/etc/hosts", filepath.Join(home, ".claude/commands/other.md")); err != nil {
		t.Fatal(err)
	}
	a.cfg.AgentConfig = &guestproto.AgentConfig{
		Files: []guestproto.AgentConfigFile{{Path: ".claude/CLAUDE.md", Text: "Use spaces.\n"}},
		Links: []string{".claude/commands/ship.md"},
		Dirs:  dirs,
	}
	a.writeAgentConfig()
	if got := readTestFile(t, filepath.Join(home, ".claude/CLAUDE.md")); got != "Mine.\n\n"+configBlock("Use spaces.\n") {
		t.Errorf("the instruction file is now %q", got)
	}
	if got := link(".claude/skills/review"); got != "" {
		t.Errorf("the old link stays: %q", got)
	}
	if link(".claude/commands/ship.md") == "" || link(".claude/commands/other.md") != "/etc/hosts" {
		t.Error("the guest agent removed a link that must stay")
	}

	// The setting is off now.
	a.cfg.AgentConfig = &guestproto.AgentConfig{Files: []guestproto.AgentConfigFile{{Path: ".claude/CLAUDE.md"}}, Dirs: dirs}
	a.writeAgentConfig()
	if got := readTestFile(t, filepath.Join(home, ".claude/CLAUDE.md")); got != "Mine.\n" {
		t.Errorf("the instruction file is now %q", got)
	}
	if link(".claude/commands/ship.md") != "" || link(".claude/commands/other.md") == "" {
		t.Error("the links are not correct after a start with no configuration")
	}
}

// TestWriteAgentConfigOff checks that a start with no configuration makes
// nothing, and removes a file that has only the section.
func TestWriteAgentConfigOff(t *testing.T) {
	off := &guestproto.AgentConfig{Files: []guestproto.AgentConfigFile{{Path: ".codex/AGENTS.md"}}, Dirs: []string{".codex/skills"}}
	a, home, log := configAgent(t, off)
	a.writeAgentConfig()
	if list, err := os.ReadDir(home); err != nil || len(list) != 0 {
		t.Errorf("the home folder has %v, %v", list, err)
	}
	if log.Len() != 0 {
		t.Errorf("log: %s", log)
	}
	a.cfg.AgentConfig = &guestproto.AgentConfig{Files: []guestproto.AgentConfigFile{{Path: ".codex/AGENTS.md", Text: "x"}}}
	a.writeAgentConfig()
	a.cfg.AgentConfig = off
	a.writeAgentConfig()
	if _, err := os.Lstat(filepath.Join(home, ".codex/AGENTS.md")); !os.IsNotExist(err) {
		t.Errorf("the file with only the section stays: %v", err)
	}
}

// TestWriteAgentConfigEntries checks a skill that is a folder with links to
// its entries: the folder goes with the links, unless it has other files.
func TestWriteAgentConfigEntries(t *testing.T) {
	c := &guestproto.AgentConfig{
		Links: []string{".agents/skills/a/SKILL.md", ".agents/skills/b/SKILL.md", ".agents/skills/b/bin"},
		Dirs:  []string{".agents/skills"},
	}
	a, home, log := configAgent(t, c, c.Links...)
	a.writeAgentConfig()
	for _, l := range c.Links {
		if s, err := os.Readlink(filepath.Join(home, l)); err != nil || s != guestproto.AgentConfigDir+"/"+l {
			t.Errorf("%s: %q, %v", l, s, err)
		}
	}
	writeTestFile(t, filepath.Join(home, ".agents/skills/b/notes"), "of the agent", 0o644)
	c.Links = nil
	a.writeAgentConfig()
	if list, err := os.ReadDir(filepath.Join(home, ".agents/skills")); err != nil || len(list) != 1 || list[0].Name() != "b" {
		t.Errorf("the skills folder has %v, %v\n%s", list, err, log)
	}
	if list, err := os.ReadDir(filepath.Join(home, ".agents/skills/b")); err != nil || len(list) != 1 || list[0].Name() != "notes" {
		t.Errorf("the folder b has %v, %v", list, err)
	}
}

// TestWriteAgentConfigLinks checks that the guest agent follows no link and
// refuses a configuration that is not valid.
func TestWriteAgentConfigLinks(t *testing.T) {
	c := &guestproto.AgentConfig{
		Files: []guestproto.AgentConfigFile{{Path: ".gemini/GEMINI.md", Text: "x"}},
		Links: []string{".gemini/skills/a"},
		Dirs:  []string{".gemini/skills"},
	}
	a, home, log := configAgent(t, c, ".gemini/skills/a/SKILL.md")
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(home, ".gemini")); err != nil {
		t.Fatal(err)
	}
	a.writeAgentConfig()
	if list, _ := os.ReadDir(other); len(list) != 0 {
		t.Errorf("the guest agent wrote in the target of a link: %v", list)
	}
	if n := strings.Count(log.String(), "~/.gemini"); n != 3 {
		t.Errorf("the log names %d problems, want 3:\n%s", n, log)
	}

	c = &guestproto.AgentConfig{Links: []string{"../../etc/cron.d/x"}}
	a, home, log = configAgent(t, c)
	a.writeAgentConfig()
	if list, _ := os.ReadDir(home); len(list) != 0 || !strings.Contains(log.String(), "not a clean path") {
		t.Errorf("%v, log: %s", list, log)
	}
}
