package sandbox

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/skills"
)

// putSkill adds a skill with one file and a script to the store.
func putSkill(t *testing.T, st *skills.Store, name, text, workspace string) {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range []struct {
		name, text string
		mode       int64
	}{{"SKILL.md", text, 0o644}, {"scripts/run.sh", "#!/bin/sh\n", 0o755}} {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.name, Size: int64(len(f.text)), Mode: f.mode}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	sk := skills.Skill{Name: name, Source: "/src/" + name, Scope: skills.ScopeUser}
	if workspace != "" {
		sk.Scope, sk.Workspace = skills.ScopeProject, workspace
	}
	if _, err := st.Put(sk, &b, true); err != nil {
		t.Fatal(err)
	}
}

// TestSkills checks the skills of the store in a sandbox: the place for each
// agent, the scope, the read-only mount, and a skill with the name of a skill
// of the user.
func TestSkills(t *testing.T) {
	st := skills.NewStore(filepath.Join(t.TempDir(), "skills"))
	te := newTestEnv(t, func(_ *testEnv, o *Options) { o.Skills = st })
	configHome(t, te)
	ws, other := workspaceDir(t, "x"), workspaceDir(t, "y")
	putSkill(t, st, "pdf", "of the user", "")
	putSkill(t, st, "pdf", "of the project", ws)
	putSkill(t, st, "review", "of the store", "")

	for _, tc := range []struct{ agent, workspace, folder, text string }{
		{"claude", ws, ".claude/skills", "of the project"},
		{"codex", other, ".agents/skills", "of the user"},
	} {
		sb := te.create(CreateRequest{Agent: tc.agent, Name: tc.agent, Workspace: tc.workspace, Start: true})
		s := te.drv.spec(sb.ID)
		c := s.Guest.AgentConfig
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c.Links, []string{tc.folder + "/pdf", tc.folder + "/review"}) {
			t.Errorf("%s: links %v", tc.agent, c.Links)
		}
		mt, ok := configMount(s)
		if !ok || !mt.ReadOnly {
			t.Fatalf("%s: mount %+v, %v", tc.agent, mt, ok)
		}
		if b, err := os.ReadFile(filepath.Join(mt.Source, tc.folder, "pdf", "SKILL.md")); err != nil || string(b) != tc.text {
			t.Errorf("%s: the skill has %q, %v", tc.agent, b, err)
		}
	}

	// With the configuration of the user, its skill with the same name wins.
	te.setSettings(func(s *config.Settings) { s.AgentConfig = config.AgentConfigShare })
	te.mustOp(te.m.Stop(bg, "claude", 0))
	te.mustOp(te.m.Start(bg, "claude"))
	s := te.drv.spec(te.get("claude").ID)
	if want := []string{".claude/skills/review", ".claude/commands/ship.md", ".claude/skills/pdf"}; !slices.Equal(s.Guest.AgentConfig.Links, want) {
		t.Errorf("links %v, want %v", s.Guest.AgentConfig.Links, want)
	}
	mt, _ := configMount(s)
	if b, _ := os.ReadFile(filepath.Join(mt.Source, ".claude/skills/review/SKILL.md")); string(b) != "review" {
		t.Errorf("the skill of the user has %q", b)
	}
	if w := strings.Join(te.get("claude").Warnings, "\n"); !strings.Contains(w, skillsPrefix+"the sandbox does not get the skill review") {
		t.Errorf("warnings %q", w)
	}

	// The next start has no skill that the user removed, and no old warning.
	for _, n := range []string{"pdf", "review"} {
		if _, err := st.Remove(n, skills.ScopeUser, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Remove("pdf", skills.ScopeProject, ws); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Stop(bg, "claude", 0))
	te.mustOp(te.m.Start(bg, "claude"))
	if l := te.drv.spec(te.get("claude").ID).Guest.AgentConfig.Links; slices.Contains(l, ".claude/skills/pdf") {
		t.Errorf("links after the remove %v", l)
	}
	if w := strings.Join(te.get("claude").Warnings, "\n"); strings.Contains(w, skillsPrefix) {
		t.Errorf("warnings after the remove %q", w)
	}
}
