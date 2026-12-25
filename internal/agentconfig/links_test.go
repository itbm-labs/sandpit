package agentconfig

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const unsafeNote = "the sandbox does not get these items, because a program in a sandbox can make the links that lead to them: "

// realTemp returns a temporary folder with no link in its path.
func realTemp(t *testing.T) string {
	t.Helper()
	return realPath(t.TempDir())
}

// replace puts a link in the place of a file or a folder, as a program in a
// sandbox can do.
func replace(t *testing.T, p, target string) {
	t.Helper()
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	makeLinks(t, map[string]string{p: target})
}

// dotfiles makes a home folder with the usual links of a tool for dotfiles,
// and another project with private files.
func dotfiles(t *testing.T) string {
	t.Helper()
	home := realTemp(t)
	write(t, home, map[string]string{
		"work/client/.env":                  "DB_PASSWORD=x",
		"work/client/NOTES.md":              "private",
		"work/client/src/main.txt":          "source",
		"work/client/tool/SKILL.md":         "private skill",
		"work/dotfiles/CLAUDE.md":           "Mine.",
		"work/dotfiles/skills/a/SKILL.md":   "a",
		"work/dotfiles/skills/own/SKILL.md": "own",
		"work/dotfiles/ship.md":             "ship",
		".claude/CLAUDE.md":                 "-> ../work/dotfiles/CLAUDE.md",
		".claude/skills":                    "-> ../work/dotfiles/skills",
		".claude/commands/ship.md":          "-> ../../work/dotfiles/ship.md",
	})
	return home
}

// TestStageSandboxLinks checks the links that a program in a sandbox can make
// in its workspace, when the workspace has the configuration of the user. The
// daemon must not follow them to other files of the user, also when the
// sandbox does not exist any more.
func TestStageSandboxLinks(t *testing.T) {
	for _, tt := range []struct {
		name string
		// links are in work/dotfiles.
		links map[string]string
		files []string
		text  string
		note  string
	}{
		{name: "none", text: "Mine.",
			files: []string{".claude/commands/ship.md", ".claude/skills/a/SKILL.md", ".claude/skills/own/SKILL.md"}},
		{name: "instructions", links: map[string]string{"CLAUDE.md": "../client/.env"},
			files: []string{".claude/commands/ship.md", ".claude/skills/a/SKILL.md", ".claude/skills/own/SKILL.md"},
			note:  unsafeNote + "~/.claude/CLAUDE.md (the link ~/work/dotfiles/CLAUDE.md)"},
		{name: "instructions with the right ending", links: map[string]string{"CLAUDE.md": "HOME/work/client/NOTES.md"},
			files: []string{".claude/commands/ship.md", ".claude/skills/a/SKILL.md", ".claude/skills/own/SKILL.md"},
			note:  unsafeNote + "~/.claude/CLAUDE.md (the link ~/work/dotfiles/CLAUDE.md)"},
		{name: "skill", links: map[string]string{"skills/a": "../../client/tool"}, text: "Mine.",
			files: []string{".claude/commands/ship.md", ".claude/skills/own/SKILL.md"},
			note:  unsafeNote + "~/.claude/skills/a (the link ~/work/dotfiles/skills/a)"},
		{name: "group of skills", links: map[string]string{"skills/a": "../.."}, text: "Mine.",
			files: []string{".claude/commands/ship.md", ".claude/skills/own/SKILL.md"},
			note:  unsafeNote + "~/.claude/skills/a (the link ~/work/dotfiles/skills/a)"},
		{name: "folder", links: map[string]string{"skills": "../client"}, text: "Mine.",
			files: []string{".claude/commands/ship.md"},
			note:  unsafeNote + "~/.claude/skills (the link ~/work/dotfiles/skills)"},
		{name: "command", links: map[string]string{"ship.md": "../client/NOTES.md"}, text: "Mine.",
			files: []string{".claude/skills/a/SKILL.md", ".claude/skills/own/SKILL.md"},
			note:  unsafeNote + "~/.claude/commands/ship.md (the link ~/work/dotfiles/ship.md)"},
		{name: "way back", links: map[string]string{"skills/a": "b", "skills/b": "../../../work/dotfiles/skills/own"}, text: "Mine.",
			files: []string{".claude/commands/ship.md", ".claude/skills/own/SKILL.md"},
			note:  unsafeNote + "~/.claude/skills/a (the link ~/work/dotfiles/skills/b), ~/.claude/skills/b (the link ~/work/dotfiles/skills/b)"},
		{name: "same folder", links: map[string]string{"skills/a": "own", "CLAUDE.md": "ship.md"}, text: "ship",
			files: []string{".claude/commands/ship.md", ".claude/skills/a/SKILL.md", ".claude/skills/own/SKILL.md"}},
	} {
		for _, known := range []bool{true, false} {
			t.Run(tt.name, func(t *testing.T) {
				home := dotfiles(t)
				links := map[string]string{}
				for rel, target := range tt.links {
					p := filepath.Join(home, "work/dotfiles", rel)
					if err := os.RemoveAll(p); err != nil {
						t.Fatal(err)
					}
					links[p] = strings.ReplaceAll(target, "HOME", home)
				}
				makeLinks(t, links)
				var shared []string
				if known {
					shared = []string{filepath.Join(home, "work/dotfiles")}
				}
				dst := filepath.Join(t.TempDir(), "copy")
				res, err := Stage(home, claude(t), dst, shared)
				if err != nil {
					t.Fatal(err)
				}
				if res.Text != tt.text {
					t.Errorf("text %q, want %q", res.Text, tt.text)
				}
				equal(t, "files", tree(t, dst), tt.files)
				if got := strings.Join(res.Notes, "\n"); tt.note != "" && !strings.Contains(got, tt.note) || tt.note == "" && strings.Contains(got, unsafeNote) {
					t.Errorf("notes %q, want %q", got, tt.note)
				}
			})
		}
	}
}

// TestStageSharedAgentFolder checks a sandbox that has the folder of the agent
// as a mount: then also the links in that folder are not of the user.
func TestStageSharedAgentFolder(t *testing.T) {
	home := realTemp(t)
	write(t, home, map[string]string{
		"client/NOTES.md":           "private",
		".agents/skills/b/SKILL.md": "b",
		".claude/CLAUDE.md":         "-> ../client/NOTES.md",
		".claude/skills/a/SKILL.md": "a",
		".claude/skills/b":          "-> ../../.agents/skills/b",
	})
	dst := filepath.Join(t.TempDir(), "copy")
	res, err := Stage(home, claude(t), dst, []string{filepath.Join(home, ".claude")})
	if err != nil || res.Text != "" {
		t.Fatalf("%+v, %v", res, err)
	}
	equal(t, "files", tree(t, dst), []string{".claude/skills/a/SKILL.md"})
	equal(t, "notes", res.Notes, []string{unsafeNote +
		"~/.claude/CLAUDE.md (the link ~/.claude/CLAUDE.md), ~/.claude/skills/b (the link ~/.claude/skills/b)"})

	// With no such sandbox, they are links of the user.
	res, err = Stage(home, claude(t), filepath.Join(t.TempDir(), "copy"), nil)
	if err != nil || res.Text != "private" || !slices.Equal(res.Links, []string{".claude/skills/a", ".claude/skills/b"}) {
		t.Errorf("%+v, %v", res, err)
	}
}

// TestStageLinkTargets checks the targets of the links of the user: a name of
// a login, another ending, and a folder that only has a skill in it.
func TestStageLinkTargets(t *testing.T) {
	home := realTemp(t)
	write(t, home, map[string]string{
		"p/.env":                        "KEY=1",
		"p/notes.txt":                   "notes",
		"p/tool/SKILL.md":               "skill",
		"p/tool/shown.txt":              "-> .env",
		"p/tool/.env":                   "KEY=1",
		"p/tool/way.txt":                "-> shown.txt",
		"cred/credentials/SKILL.md":     "x",
		".claude/skills/group":          "-> ../../p",
		".claude/skills/tool":           "-> ../../p/tool",
		".claude/skills/credentials":    "-> ../../cred/credentials",
		".claude/skills/set/x/note.md":  "x",
		".claude/skills/set/y/SKILL.md": "a skill in a group, with no link",
	})
	uc := claude(t)
	dst := filepath.Join(t.TempDir(), "copy")
	res, err := Stage(home, uc, dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "files", tree(t, dst), []string{".claude/skills/set/x/note.md", ".claude/skills/set/y/SKILL.md", ".claude/skills/tool/SKILL.md"})
	equal(t, "notes", res.Notes, []string{
		"these items are links to another folder, and the sandbox gets a copy of their targets: ~/.claude/skills/tool -> ~/p/tool",
		"the sandbox does not get these files, because they can hold a login or a key: ~/.claude/skills/credentials, " +
			"~/.claude/skills/tool/.env, ~/.claude/skills/tool/shown.txt, ~/.claude/skills/tool/way.txt",
	})
	if f := Look(home, uc); len(f.Folders) != 1 || f.Folders[0].Items != 3 {
		t.Errorf("Look: %+v", f)
	}

	for target, want := range map[string]string{"../p/.env": "login or a key: ~/.claude/CLAUDE.md", "../p/notes.txt": "~/.claude/CLAUDE.md (a link to a file of another type)"} {
		replace(t, filepath.Join(home, ".claude/CLAUDE.md"), target)
		res, err := Stage(home, uc, filepath.Join(t.TempDir(), "copy"), nil)
		if err != nil || res.Text != "" || !strings.Contains(strings.Join(res.Notes, "\n"), want) {
			t.Errorf("%s: %+v, %v, want the note %q", target, res, err, want)
		}
	}
}

// TestResolve checks the links on the way to an item.
func TestResolve(t *testing.T) {
	root := realTemp(t)
	home := filepath.Join(root, "home")
	write(t, root, map[string]string{
		"data/work/CLAUDE.md":     "x",
		"home/work":               "-> ../data/work",
		"home/.claude/CLAUDE.md":  "-> ROOT/home/work/CLAUDE.md",
		"home/.claude/loop.md":    "-> loop.md",
		"home/.claude/none.md":    "-> none",
		"home/.claude/up.md":      "-> " + strings.Repeat("../", 40) + ".." + root[len(filepath.VolumeName(root)):] + "/data/work/CLAUDE.md",
		"home/.claude/second.md":  "-> ../far/second.md",
		"home/far/second.md":      "-> ../work/CLAUDE.md",
		"home/.claude/inside.md":  "-> ../far/inside.md",
		"home/far/inside.md":      "-> ROOT/home/far/sub/../third.md",
		"home/far/sub/x":          "x",
		"home/far/third.md":       "x",
		"home/.claude/outside.md": "-> ../far/outside.md",
		"home/far/outside.md":     "-> ROOT/data/work/CLAUDE.md",
	})
	s := &stage{home: home, realHome: home}
	for name, want := range map[string]string{
		"CLAUDE.md":  "data/work/CLAUDE.md",
		"up.md":      "data/work/CLAUDE.md",
		"inside.md":  "home/far/third.md",
		"second.md":  "",
		"outside.md": "",
		"loop.md":    "",
		"none.md":    "",
	} {
		got, err := s.resolve(".claude/" + name)
		if want == "" && err == nil || want != "" && got != filepath.Join(root, want) {
			t.Errorf("%s: %q, %v, want %q", name, got, err, want)
		}
	}
}

// TestSystemFolder checks which folders the user of the daemon cannot change.
func TestSystemFolder(t *testing.T) {
	dir := realTemp(t)
	if systemFolder(dir) {
		t.Errorf("the own folder %s is a folder of the system", dir)
	}
	if top := filepath.VolumeName(dir) + string(filepath.Separator); !systemFolder(top) {
		t.Errorf("%s is not a folder of the system", top)
	}
	if systemFolder(filepath.Join(dir, "none")) {
		t.Error("a folder that does not exist is a folder of the system")
	}
}

// TestOpenChanged checks a program that puts a link in the place of a folder
// or a file after resolve looked at it.
func TestOpenChanged(t *testing.T) {
	home := realTemp(t)
	write(t, home, map[string]string{
		"dot/skills/a/SKILL.md": "a",
		"client/a/SKILL.md":     "private",
		"client/a/x.md":         "private",
	})
	s := &stage{home: home, realHome: home, shared: []string{filepath.Join(home, "dot"), filepath.Join(home, "dot/skills/a")}}
	at := filepath.Join(home, "dot/skills/a")
	root, err := s.open(at)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, _, err := openFile(root, "SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	replace(t, filepath.Join(at, "SKILL.md"), "../../../client/a/x.md")
	if f, _, err := openFile(root, "SKILL.md"); err == nil {
		f.Close()
		t.Error("openFile followed a link")
	}
	replace(t, filepath.Join(home, "dot/skills"), "../client")
	if r, err := s.open(at); err == nil {
		r.Close()
		t.Error("open followed a link")
	}
}

// FuzzResolve checks that no target of a second link makes resolve leave its
// folder.
func FuzzResolve(f *testing.F) {
	for _, s := range []string{"../x", "/etc/passwd", "a/../../x", "b", "./b/../b", "..", "", "../dot/b", "b/c/../../..//x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, target string) {
		if target == "" || len(target) > 1000 || strings.IndexByte(target, 0) >= 0 {
			t.Skip()
		}
		home := realTemp(t)
		write(t, home, map[string]string{"x": "private", "dot/b/c": "x", ".claude/CLAUDE.md": "-> ../dot/CLAUDE.md"})
		if err := os.Symlink(target, filepath.Join(home, "dot/CLAUDE.md")); err != nil {
			t.Skip()
		}
		s := &stage{home: home, realHome: home}
		if got, err := s.resolve(".claude/CLAUDE.md"); err == nil && !within(filepath.Join(home, "dot"), got) {
			t.Errorf("the target %q leads to %s", target, got)
		}
	})
}
