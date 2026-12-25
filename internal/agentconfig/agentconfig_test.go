package agentconfig

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// claude returns the list of Claude Code.
func claude(t *testing.T) *agents.UserConfig {
	t.Helper()
	ag, ok := agents.Lookup("claude")
	if !ok || ag.UserConfig == nil {
		t.Fatal("Claude Code has no UserConfig")
	}
	return ag.UserConfig
}

// write makes files with their folders. A text that starts with "-> " makes
// a link.
func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	links := map[string]string{}
	for rel, text := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(text, "-> "); ok {
			links[p] = strings.ReplaceAll(target, "ROOT", root)
		} else if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	makeLinks(t, links)
}

// makeLinks makes the links with their targets. A link to a folder comes
// after the folder: Windows has another type of link for a folder, and
// os.Symlink takes it only when the folder exists.
func makeLinks(t *testing.T, links map[string]string) {
	t.Helper()
	for broken := false; len(links) > 0; {
		n := len(links)
		for p, target := range links {
			abs := target
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(filepath.Dir(p), target)
			}
			if _, err := os.Stat(abs); err != nil && !broken {
				continue
			}
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			delete(links, p)
		}
		// The targets of the other links do not exist.
		broken = len(links) == n
	}
}

// tree returns the files below dir, sorted.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			t.Errorf("the copy has the link %s", p)
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// TestStage checks the files of the fixed list, and that nothing else of the
// folder of the agent comes in the copy.
func TestStage(t *testing.T) {
	home := t.TempDir()
	write(t, home, map[string]string{
		".claude/CLAUDE.md":                       "\ufeffUse tabs.\n",
		".claude/.credentials.json":               "secret",
		".claude/settings.json":                   "secret",
		".claude/history.jsonl":                   "secret",
		".claude/projects/p/x.jsonl":              "secret",
		".claude/plugins/a/SKILL.md":              "secret",
		".claude.json":                            "secret",
		".claude/skills/review/SKILL.md":          "skill",
		".claude/skills/review/bin/run.sh":        "#!/bin/sh",
		".claude/skills/review/.env":              "KEY=1",
		".claude/skills/review/.env.example":      "KEY=",
		".claude/skills/review/server.pem":        "key",
		".claude/skills/review/.git/config":       "git",
		".claude/skills/review/node_modules/a.js": "x",
		".claude/skills/.system/own/SKILL.md":     "x",
		".claude/skills/empty/README.md":          "no skill",
		".claude/skills/note.md":                  "no skill",
		".claude/commands/ship.md":                "ship",
		".claude/commands/git/sync.md":            "sync",
		".claude/commands/git/run.sh":             "x",
		".claude/commands/none/x.txt":             "x",
		".claude/agents/tester.md":                "agent",
		".claude/agents/x.json":                   "x",
	})
	if err := os.Chmod(filepath.Join(home, ".claude/skills/review/bin/run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	res, err := Stage(home, claude(t), dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Use tabs.\n" {
		t.Errorf("text %q", res.Text)
	}
	links := slices.Clone(res.Links)
	slices.Sort(links)
	equal(t, "links", links, []string{".claude/agents/tester.md", ".claude/commands/git", ".claude/commands/ship.md", ".claude/skills/review"})
	equal(t, "files", tree(t, dst), []string{
		".claude/agents/tester.md",
		".claude/commands/git/sync.md",
		".claude/commands/ship.md",
		".claude/skills/review/.env.example",
		".claude/skills/review/SKILL.md",
		".claude/skills/review/bin/run.sh",
		".claude/skills/review/node_modules/a.js",
	})
	if runtime.GOOS != "windows" {
		for rel, want := range map[string]fs.FileMode{"SKILL.md": 0o644, "bin/run.sh": 0o755, "bin": 0o755} {
			if fi, err := os.Stat(filepath.Join(dst, ".claude/skills/review", rel)); err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: %v, %v, want the mode %v", rel, fi, err, want)
			}
		}
	}
	equal(t, "notes", res.Notes, []string{
		"the sandbox does not get these files, because they can hold a login or a key: ~/.claude/skills/review/.env, ~/.claude/skills/review/server.pem",
	})

	// The guest agent takes the result.
	c := guestproto.AgentConfig{Links: res.Links, Files: []guestproto.AgentConfigFile{{Path: ".claude/CLAUDE.md", Text: res.Text}}}
	if err := c.Validate(); err != nil {
		t.Error(err)
	}

	f := Look(home, claude(t))
	if got, want := f.Text(), "~/.claude/CLAUDE.md, 1 item in ~/.claude/skills, 3 items in ~/.claude/commands, 1 item in ~/.claude/agents"; got != want {
		t.Errorf("Look: %q, want %q", got, want)
	}
}

// TestStageNone checks a user with no configuration, and an agent with no
// list.
func TestStageNone(t *testing.T) {
	home := t.TempDir()
	write(t, home, map[string]string{".claude/.credentials.json": "x", ".claude/skills/README.md": "x"})
	for _, uc := range []*agents.UserConfig{claude(t), nil} {
		if f := Look(home, uc); !f.Empty() || f.Text() != "" {
			t.Errorf("Look: %+v", f)
		}
		res, err := Stage(home, uc, filepath.Join(t.TempDir(), "copy"), nil)
		if err != nil || res.Text != "" || len(res.Links)+len(res.Notes) != 0 {
			t.Errorf("Stage: %+v, %v", res, err)
		}
	}
	dst := t.TempDir()
	if _, err := Stage(home, claude(t), dst, nil); err == nil {
		t.Error("Stage used a folder that exists")
	}
}

// TestStageLinks checks the links that Stage follows, with a note, and the
// links that it does not follow.
func TestStageLinks(t *testing.T) {
	root := t.TempDir()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	home := filepath.Join(root, "home")
	write(t, root, map[string]string{
		"home/.ssh/id_ed25519":        "key",
		"home/.ssh/SKILL.md":          "x",
		"home/.aws/credentials.md":    "key",
		"home/dotfiles/CLAUDE.md":     "Mine.",
		"home/dotfiles/review.md":     "review",
		"home/dotfiles/data.json":     "{}",
		"home/.agents/skills/a/x":     "x",
		"shared/pdf/SKILL.md":         "pdf",
		"shared/pdf/form.txt":         "form",
		"shared/pdf/same":             "-> form.txt",
		"shared/pdf/keys":             "-> ROOT/home/.ssh",
		"shared/pdf/id":               "-> ../../home/.ssh/id_ed25519",
		"shared/pdf/loop":             "-> .",
		"shared/pdf/broken":           "-> nothing",
		"shared/photos/a.jpg":         "x",
		"home/.claude/CLAUDE.md":      "-> ../dotfiles/CLAUDE.md",
		"home/.claude/skills/pdf":     "-> ROOT/shared/pdf",
		"home/.claude/skills/photos":  "-> ROOT/shared/photos",
		"home/.claude/skills/ssh":     "-> ROOT/home/.ssh",
		"home/.claude/skills/none":    "-> nothing",
		"home/.claude/commands/r.md":  "-> ROOT/home/dotfiles/review.md",
		"home/.claude/commands/d.md":  "-> ROOT/home/dotfiles/data.json",
		"home/.claude/commands/k.md":  "-> ROOT/home/.aws/credentials.md",
		"home/.claude/commands/r2.md": "-> r3.md",
		"home/.claude/commands/r3.md": "r3",
		"home/.claude/agents":         "-> ROOT/home/.aws",
	})
	dst := filepath.Join(t.TempDir(), "copy")
	res, err := Stage(home, claude(t), dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Mine." {
		t.Errorf("text %q", res.Text)
	}
	equal(t, "files", tree(t, dst), []string{
		".claude/commands/r.md",
		".claude/commands/r2.md",
		".claude/commands/r3.md",
		".claude/skills/pdf/SKILL.md",
		".claude/skills/pdf/form.txt",
		".claude/skills/pdf/same",
	})
	equal(t, "notes", res.Notes, []string{
		"these items are links to another folder, and the sandbox gets a copy of their targets: " +
			"~/.claude/CLAUDE.md -> ~/dotfiles/CLAUDE.md, ~/.claude/skills/pdf -> " + filepath.Join(root, "shared", "pdf") + ", ~/.claude/commands/r.md -> ~/dotfiles/review.md",
		"the sandbox does not get these links, because they leave their folder: ~/.claude/skills/pdf/broken, ~/.claude/skills/pdf/id, ~/.claude/skills/pdf/keys",
		"the sandbox does not get these items: ~/.claude/skills/pdf/loop (a link to a folder), ~/.claude/skills/ssh (a link to private data), " +
			"~/.claude/commands/d.md (a link to a file of another type), ~/.claude/commands/k.md (a link to private data), ~/.claude/agents (a link to private data)",
	})
}

// TestStageLinkedFolder checks a home folder where a tool for dotfiles links
// the complete folder of the agent, and one agent that uses the file of
// another one.
func TestStageLinkedFolder(t *testing.T) {
	home := t.TempDir()
	write(t, home, map[string]string{
		"dotfiles/claude/CLAUDE.md":         "Mine.",
		"dotfiles/claude/skills/a/SKILL.md": "a",
		".claude":                           "-> dotfiles/claude",
		".codex/AGENTS.md":                  "-> ../.claude/CLAUDE.md",
	})
	res, err := Stage(home, claude(t), filepath.Join(t.TempDir(), "copy"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Mine." || !slices.Equal(res.Links, []string{".claude/skills/a"}) {
		t.Errorf("%+v", res)
	}
	equal(t, "notes", res.Notes, []string{"these items are links to another folder, and the sandbox gets a copy of their targets: " +
		"~/.claude/CLAUDE.md -> ~/dotfiles/claude/CLAUDE.md, ~/.claude/skills -> ~/dotfiles/claude/skills"})

	codex, _ := agents.Lookup("codex")
	res, err = Stage(home, codex.UserConfig, filepath.Join(t.TempDir(), "copy"), nil)
	if err != nil || res.Text != "Mine." || len(res.Notes) != 1 {
		t.Errorf("codex: %+v, %v", res, err)
	}
}

// TestStageEntries checks an agent that finds no skill whose folder is a
// link: the links go to the entries of the skill.
func TestStageEntries(t *testing.T) {
	home := t.TempDir()
	write(t, home, map[string]string{
		"AGENTS.md":                        "Mine.",
		".agents/skills/a/SKILL.md":        "a",
		".agents/skills/a/scripts/x/y.sh":  "x",
		".agents/skills/b/SKILL.md":        "b",
		".agents/skills/b/credentials.txt": "x",
	})
	ag, _ := agents.Lookup("docker-agent")
	res, err := Stage(home, ag.UserConfig, filepath.Join(t.TempDir(), "copy"), nil)
	if err != nil || res.Text != "Mine." {
		t.Fatalf("%+v, %v", res, err)
	}
	equal(t, "links", res.Links, []string{".agents/skills/a/SKILL.md", ".agents/skills/a/scripts", ".agents/skills/b/SKILL.md", ".agents/skills/b/credentials.txt"})
}

// TestStageRefuses checks the instruction files that a sandbox cannot get.
func TestStageRefuses(t *testing.T) {
	for _, tt := range []struct{ name, text, want string }{
		{"long", strings.Repeat("a", guestproto.MaxAgentConfigText+1), "because they are too large: ~/.claude/CLAUDE.md"},
		{"binary", "a\x00b", "~/.claude/CLAUDE.md (it is not UTF-8 text)"},
		{"marker", guestproto.AgentConfigEnd, "~/.claude/CLAUDE.md (it has a line that marks a section of Sandpit)"},
		{"key", "-> ../.ssh/id", "~/.claude/CLAUDE.md (a link to private data)"},
	} {
		home := t.TempDir()
		write(t, home, map[string]string{".ssh/id": "key", ".claude/CLAUDE.md": tt.text})
		res, err := Stage(home, claude(t), filepath.Join(t.TempDir(), "copy"), nil)
		if err != nil || res.Text != "" || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], tt.want) {
			t.Errorf("%s: %+v, %v, want the note %q", tt.name, res, err, tt.want)
		}
	}
}

// TestStageLimits checks that a skill that is too large stays out as a whole,
// that the other skills come in the copy, and the limit of the items.
func TestStageLimits(t *testing.T) {
	home := t.TempDir()
	files := map[string]string{".claude/skills/a/SKILL.md": "a", ".claude/skills/big/SKILL.md": "b", ".claude/skills/z/SKILL.md": "z"}
	for i := range guestproto.MaxAgentConfigLinks {
		files[".claude/commands/c"+strconv.Itoa(i)+".md"] = "c"
	}
	write(t, home, files)
	big := filepath.Join(home, ".claude/skills/big/data")
	if err := os.WriteFile(big, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, maxFile+1); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	res, err := Stage(home, claude(t), dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Links) != guestproto.MaxAgentConfigLinks || res.Links[0] != ".claude/skills/a" || res.Links[1] != ".claude/skills/z" {
		t.Errorf("%d links, %q", len(res.Links), res.Links[:2])
	}
	if _, err := os.Lstat(filepath.Join(dst, ".claude/skills/big")); !os.IsNotExist(err) {
		t.Errorf("a part of the large skill is in the copy: %v", err)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "too large: ~/.claude/skills/big, ~/.claude/commands/c998.md, ~/.claude/commands/c999.md") {
		t.Errorf("notes %q", res.Notes)
	}
	c := guestproto.AgentConfig{Links: res.Links, Dirs: []string{".claude/skills", ".claude/commands", ".claude/agents", ".claude/rules"}}
	if err := c.Validate(); err != nil {
		t.Error(err)
	}
}
