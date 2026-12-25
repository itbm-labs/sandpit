package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/gitsource"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func writeSkill(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\nlicense: MIT\ndescription: \"a\\e[2J\"\n---\n"+text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) skills() []api.Skill {
	h.t.Helper()
	h.mustRun(0, "skill", "ls", "--json")
	var out []api.Skill
	if err := json.Unmarshal([]byte(h.out()), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// TestSkillFolder adds, updates and removes the skill of a folder.
func TestSkillFolder(t *testing.T) {
	h := newHarness(t)
	dir := filepath.Join(h.wd, "my", "notes")
	writeSkill(t, dir, "notes", "one")

	h.mustRun(0, "skill", "add", "./my/notes", "--dry-run")
	if out := h.out(); !strings.Contains(out, "License:      MIT") || !strings.Contains(out, "Source:       ") || len(h.skills()) != 0 {
		t.Errorf("dry run %q", out)
	}
	h.mustRun(0, "skill", "add", "./my/notes", "--agent", "claude")
	assertClean(t, "skill add", h.out())
	l := h.skills()
	if len(l) != 1 || l[0].Name != "notes" || l[0].Commit != nil || !strings.HasSuffix(l[0].Source, filepath.Join("my", "notes")) || len(deref(l[0].Agents)) != 1 {
		t.Fatalf("skills %+v", l)
	}
	if h.run("skill", "add", "./my/notes") == 0 || !strings.Contains(h.errs(), "--replace") {
		t.Errorf("the second add: %q", h.errs())
	}
	h.mustRun(0, "skill", "update")
	if !strings.Contains(h.errs(), "no change") {
		t.Errorf("update with no change: %q", h.errs())
	}
	writeSkill(t, dir, "notes", "two")
	h.mustRun(0, "skill", "update", "notes")
	if n := h.skills(); !strings.Contains(h.errs()+n[0].Digest, "sha256:") || n[0].Digest == l[0].Digest || len(deref(n[0].Agents)) != 1 {
		t.Errorf("the update changed nothing: %+v", n)
	}
	h.mustRun(0, "skill", "ls")
	assertClean(t, "skill ls", h.out())

	// The scope project is the current folder.
	h.mustRun(0, "skill", "add", "./my/notes", "--project")
	if n := h.skills(); len(n) != 2 || n[1].Scope != api.SkillScopeProject || str(n[1].Workspace) == "" {
		t.Errorf("skills %+v", n)
	}
	h.mustRun(0, "skill", "rm", "notes", "--project")
	h.mustRun(0, "skill", "rm", "notes")
	if h.run("skill", "rm", "notes") == 0 || len(h.skills()) != 0 {
		t.Error("the skill is still there")
	}
	for _, args := range [][]string{{"./nothing"}, {"./my"}, {"http://git.example.com/a/b"}, {"./my/notes", "--ref", "main"}, {".", "--path", "../x"}} {
		if len(args) == 1 && args[0] == "./my" {
			writeSkill(t, filepath.Join(h.wd, "my", "other"), "other", "x")
		}
		if h.run(append([]string{"skill", "add"}, args...)...) == 0 {
			t.Errorf("skill add %v works", args)
		}
	}
}

// TestSkillGit adds the skills of a Git source and updates them: the ref stays
// and the commit changes.
func TestSkillGit(t *testing.T) {
	h := newHarness(t)
	commit, text := strings.Repeat("a", 40), "one"
	old := fetchGit
	t.Cleanup(func() { fetchGit = old })
	fetchGit = func(_ context.Context, src gitsource.Source, dir string) (string, string, error) {
		writeSkill(t, filepath.Join(dir, "skills", "pdf"), "pdf", text)
		writeSkill(t, filepath.Join(dir, ".hidden", "doc"), "doc", "x")
		return commit, filepath.Join(dir, filepath.FromSlash(src.Path)), nil
	}
	const url = "https://git.example.com/acme/skills"
	if h.run("skill", "add", url) == 0 || !strings.Contains(h.errs(), "--path .hidden/doc") {
		t.Errorf("a source with two skills: %q", h.errs())
	}
	h.mustRun(0, "skill", "add", url, "--all", "--ref", "v1")
	l := h.skills()
	if len(l) != 2 || str(l[0].Path) != ".hidden/doc" || str(l[1].Path) != "skills/pdf" || str(l[1].Commit) != commit || str(l[1].Ref) != "v1" || l[1].Source != url {
		t.Fatalf("skills %+v", l)
	}
	commit, text = strings.Repeat("b", 40), "two"
	h.mustRun(0, "skill", "update", "pdf", "--dry-run")
	if !strings.Contains(h.errs(), "aaaaaaaaaaaa -> bbbbbbbbbbbb") || str(h.skills()[1].Commit) != str(l[1].Commit) {
		t.Errorf("dry run: %q", h.errs())
	}
	h.mustRun(0, "skill", "update", "pdf")
	if n := h.skills(); str(n[1].Commit) != commit || str(n[1].Ref) != "v1" {
		t.Errorf("skills %+v", n)
	}
	// A skill with a full commit as its ref does not move.
	h.mustRun(0, "skill", "add", url+"#ref="+commit+"&path=skills/pdf", "--replace")
	commit = strings.Repeat("c", 40)
	h.mustRun(0, "skill", "update", "pdf")
	if !strings.Contains(h.errs(), "stays at the commit bbbbbbbbbbbb") {
		t.Errorf("update of a pinned skill: %q", h.errs())
	}
}
