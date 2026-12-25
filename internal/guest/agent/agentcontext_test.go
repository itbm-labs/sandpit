//go:build linux

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// contextAgent returns an agent with a test root, an agent user with the
// home folder /home/agent and the given context.
func contextAgent(t *testing.T, files ...guestproto.ContextFile) (*agent, string, *testWriter) {
	t.Helper()
	name, uid, gid := agentUserForTest()
	root := sysRoot(t.TempDir())
	writeTestFile(t, root.path("/etc/passwd"), fmt.Sprintf("%s:x:%d:%d::/home/agent:/bin/sh\n", name, uid, gid), 0o644)
	home := root.path("/home/agent")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	log := &testWriter{}
	a := &agent{sys: root, log: newLogger(log), cfg: guestproto.Config{AgentUser: name, AgentHome: "/home/agent", Context: files}}
	return a, home, log
}

// TestWriteContext checks that the boot step writes the section, keeps the
// text of the user, and writes nothing for a home folder that the daemon
// did not check.
func TestWriteContext(t *testing.T) {
	_, uid, _ := agentUserForTest()
	section := "## Sandpit\n\nYou run in a sandbox.\n"
	a, home, log := contextAgent(t, guestproto.ContextFile{Path: ".claude/CLAUDE.md", Section: section})
	file := filepath.Join(home, ".claude/CLAUDE.md")
	a.writeContext()
	checkTestFile(t, file, profileBlock(section), 0o644, uid)
	if !strings.Contains(log.String(), "wrote the agent context to ~/.claude/CLAUDE.md") {
		t.Errorf("log %q", log.String())
	}

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, file, "# Mine\n", 0o600)
	a.writeContext()
	if got := readTestFile(t, file); got != "# Mine\n\n"+profileBlock(section) {
		t.Errorf("the file has %q", got)
	}

	// Another home folder than that of the config: the daemon did not
	// check its mounts.
	a, home, log = contextAgent(t, guestproto.ContextFile{Path: "AGENTS.md", Section: section})
	a.cfg.AgentHome = "/home/other"
	a.writeContext()
	if _, err := os.Lstat(filepath.Join(home, "AGENTS.md")); !os.IsNotExist(err) || !strings.Contains(log.String(), "is not /home/other") {
		t.Errorf("other home folder: %v, log %q", err, log.String())
	}

	// Items that are not valid change nothing.
	a, home, log = contextAgent(t, guestproto.ContextFile{Path: "AGENTS.md", Section: section}, guestproto.ContextFile{Path: "../x", Section: section})
	a.writeContext()
	if _, err := os.Lstat(filepath.Join(home, "AGENTS.md")); !os.IsNotExist(err) || !strings.Contains(log.String(), "write the agent context: context file 1") {
		t.Errorf("invalid context: %v, log %q", err, log.String())
	}
}

// TestWriteContextRemove checks that an item with no section removes the
// section of an earlier start, and only that.
func TestWriteContextRemove(t *testing.T) {
	block := profileBlock("## Sandpit\n")
	a, home, log := contextAgent(t,
		guestproto.ContextFile{Path: "only.md"}, guestproto.ContextFile{Path: ".x/mine.md"},
		guestproto.ContextFile{Path: "none.md"}, guestproto.ContextFile{Path: ".missing/a.md"},
		guestproto.ContextFile{Path: "link.md"}, guestproto.ContextFile{Path: ".linkdir/a.md"})
	writeTestFile(t, filepath.Join(home, "only.md"), block, 0o644)
	writeTestFile(t, filepath.Join(home, ".x/mine.md"), "# Mine\n\n"+block, 0o600)
	writeTestFile(t, filepath.Join(home, "none.md"), "# Other\n", 0o600)
	other := t.TempDir()
	writeTestFile(t, filepath.Join(other, "a.md"), block, 0o644)
	if err := os.Symlink(filepath.Join(other, "a.md"), filepath.Join(home, "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(home, ".linkdir")); err != nil {
		t.Fatal(err)
	}
	a.writeContext()
	if _, err := os.Lstat(filepath.Join(home, "only.md")); !os.IsNotExist(err) {
		t.Errorf("the file with only the section: %v", err)
	}
	checkTestFile(t, filepath.Join(home, ".x/mine.md"), "# Mine\n", 0o600, 0)
	checkTestFile(t, filepath.Join(home, "none.md"), "# Other\n", 0o600, 0)
	if _, err := os.Lstat(filepath.Join(home, ".missing")); !os.IsNotExist(err) {
		t.Errorf("the step made a folder: %v", err)
	}
	if got := readTestFile(t, filepath.Join(other, "a.md")); got != block {
		t.Errorf("the target of the link has %q", got)
	}
	for _, want := range []string{"~/link.md: the file is a symbolic link", "~/.linkdir/a.md: open a folder of the path"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("no %q in the log %q", want, log.String())
		}
	}
}
