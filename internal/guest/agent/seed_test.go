//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The boot writes the seed files with their modes and the agent user as the
// owner, and merges the MCP entry into a settings file that comes from a
// seed.
func TestSeedsBoot(t *testing.T) {
	g := startGuest(t, guestproto.Config{
		Seeds: []guestproto.SeedFile{
			{Path: ".claude.json", Content: `{"theme":"dark"}`},
			{Path: ".config/agent/run.sh", Content: "#!/bin/sh\necho private\n", Mode: 0o755},
		},
		Files: []guestproto.AgentFile{testMCPFile("sandpit-mcp-new")},
	}, nil)
	waitBoot(t, g)
	home := filepath.Join(g.root, "home/agent")
	if got := readTestFile(t, filepath.Join(home, ".claude.json")); !strings.Contains(got, `"theme"`) || !strings.Contains(got, "sandpit-mcp-new") {
		t.Errorf("the settings file has %s", got)
	}
	script := filepath.Join(home, ".config/agent/run.sh")
	if got := readTestFile(t, script); got != "#!/bin/sh\necho private\n" {
		t.Errorf("the script has %q", got)
	}
	_, uid, gid := agentUserForTest()
	if u, gr, mode := statOwner(t, script); u != uid || gr != gid || mode.Perm() != 0o755 {
		t.Errorf("the script has the owner %d:%d and the mode %v", u, gr, mode)
	}
	if log := g.log.String(); !strings.Contains(log, "wrote the seed file ~/.config/agent/run.sh") || strings.Contains(log, "private") {
		t.Errorf("the log is not right:\n%s", log)
	}
}

// Seed files that are not valid go to the log, and the boot goes on.
func TestSeedsBootInvalid(t *testing.T) {
	g := startGuest(t, guestproto.Config{Seeds: []guestproto.SeedFile{{Path: "../escape"}}}, nil)
	waitBoot(t, g)
	if !strings.Contains(g.log.String(), "write the seed files: seed files: file 0") {
		t.Errorf("the log does not tell the error:\n%s", g.log.String())
	}
	if _, err := os.Lstat(filepath.Join(g.root, "home/escape")); err == nil {
		t.Error("the file escaped the home folder")
	}
}

func TestWriteSeed(t *testing.T) {
	_, uid, gid := agentUserForTest()
	home := t.TempDir()
	if err := os.Chown(home, uid, gid); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, "settings")
	write := func(f guestproto.SeedFile) (bool, error) { return writeSeed(home, uid, gid, f) }
	if ok, err := write(guestproto.SeedFile{Path: "settings", Content: "one"}); !ok || err != nil {
		t.Fatalf("the first write = %v, %v", ok, err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the file has the mode %v, %v", fi.Mode(), err)
	}
	// The file of the user stays, and overwrite replaces it.
	if ok, err := write(guestproto.SeedFile{Path: "settings", Content: "two"}); ok || err != nil {
		t.Errorf("a write over a file = %v, %v, want kept", ok, err)
	}
	if got := readTestFile(t, p); got != "one" {
		t.Errorf("the file has %q, want one", got)
	}
	if ok, err := write(guestproto.SeedFile{Path: "settings", Content: "two", Overwrite: true}); !ok || err != nil {
		t.Errorf("an overwrite = %v, %v", ok, err)
	}
	if got := readTestFile(t, p); got != "two" {
		t.Errorf("the file has %q, want two", got)
	}
	// A symbolic link is never followed: not the file, and not a folder.
	outside := filepath.Join(t.TempDir(), "outside")
	writeTestFile(t, outside, "host", 0o644)
	if err := os.Symlink(outside, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := write(guestproto.SeedFile{Path: "link", Content: "x", Overwrite: true}); err != nil {
		t.Errorf("an overwrite of a link: %v", err)
	}
	if got := readTestFile(t, outside); got != "host" {
		t.Errorf("the write went through the link: %q", got)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(home, "dir")); err != nil {
		t.Fatal(err)
	}
	if ok, err := write(guestproto.SeedFile{Path: "dir/x", Content: "x"}); ok || err == nil {
		t.Errorf("a write through a linked folder = %v, %v, want an error", ok, err)
	}
	if err := os.Mkdir(filepath.Join(home, "folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ok, err := write(guestproto.SeedFile{Path: "folder", Content: "x", Overwrite: true}); ok || err == nil {
		t.Errorf("a write over a folder = %v, %v, want an error", ok, err)
	}
}
