package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// importOfficial imports a test image with the tag ref into the template
// store, as the import of a first-use build does.
func importOfficial(t *testing.T, te *testEnv, ref string) {
	t.Helper()
	tag, err := name.NewTag(ref)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(realTempDir(t), "image.tar")
	img := testImage(t, map[string]string{templates.LabelAgentName: "kiro"}, "/home/agent/workspace")
	if err := tarball.WriteToFile(p, tag, img); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.PullTemplate(bg, "docker-archive:"+p))
}

// The daemon does not build or pull an official agent template: a create
// that needs one that the store does not have fails at once with a hint.
func TestOfficialTemplateMissing(t *testing.T) {
	te := newTestEnv(t)
	cur, err := officialtemplates.RefFor("kiro", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless})
	e := wantCode(t, err, CodeNotFound)
	if !strings.Contains(e.Message, "the official template "+cur+" is not built on this host") ||
		e.Hint != "Build it once with the CLI: sandpit run kiro, or sandpit template build --official kiro" {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}

	// The name follows templates.base_image.
	base := "registry.example.com/sandpit/base:7"
	te.setSettings(func(s *config.Settings) { s.Templates.BaseImage = base })
	other, err := officialtemplates.RefFor("kiro", base)
	if err != nil {
		t.Fatal(err)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless})
	if e := wantCode(t, err, CodeNotFound); !strings.Contains(e.Message, other) || other == cur {
		t.Errorf("error %q, want the name %s", e.Message, other)
	}

	// A name of another version or base image gets another hint.
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Template: cur})
	e = wantCode(t, err, CodeNotFound)
	if !strings.Contains(e.Message, "is not the one of this Sandpit version and base image") || !strings.Contains(e.Hint, "--official kiro") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}

	// The daemon never pulls an official name, also not for template
	// pull. The registry host does not resolve, and the error says why.
	o, err := te.m.PullTemplate(bg, other)
	if err != nil {
		t.Fatal(err)
	}
	o = te.wait(o)
	if o.State != OpFailed || o.Err == nil || o.Err.Code != CodeNotFound || !strings.Contains(o.Err.Hint, "sandpit run kiro") {
		t.Fatalf("pull op %+v, error %+v", o, o.Err)
	}
}

// Once the CLI imported the template, the default template of the agent
// works.
func TestOfficialTemplateBuilt(t *testing.T) {
	te := newTestEnv(t)
	cur, err := officialtemplates.RefFor("kiro", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	importOfficial(t, te, cur)
	sb := te.create(CreateRequest{Agent: "kiro", Mode: ModeMountless})
	if sb.Template.Ref != cur || sb.Template.Digest == "" {
		t.Fatalf("template %+v, want %s", sb.Template, cur)
	}
	// An explicit reference to the name works too.
	sb = te.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-explicit", Template: cur})
	if sb.Template.Ref != cur {
		t.Fatalf("template %+v", sb.Template)
	}
	// Another base image gives another name, which is not built.
	te.setSettings(func(s *config.Settings) { s.Templates.BaseImage = "registry.example.com/sandpit/base:7" })
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-other"})
	wantCode(t, err, CodeNotFound)
}

// refuseOfficialPull keeps all other references.
func TestRefuseOfficialPull(t *testing.T) {
	for _, ref := range []string{"ghcr.io/itbm-labs/sandpit/base:1", "oci-layout:/x:y", "docker-archive:/x.tar", "sandpit.invalid/nope:1", "ghcr.io/itbm-labs/sandpit/kiro:1"} {
		if e := refuseOfficialPull(ref, officialtemplates.DefaultBaseImage()); e != nil {
			t.Errorf("%s: %v", ref, e)
		}
	}
	if e := refuseOfficialPull("sandpit.invalid/codex:0123456789ab", officialtemplates.DefaultBaseImage()); e == nil || e.Code != CodeNotFound {
		t.Errorf("an official name: %v", e)
	}
}

// A missing official template does not stop the reuse of an existing
// sandbox: after an upgrade, the sandbox keeps its template.
func TestOfficialTemplateReuse(t *testing.T) {
	te := newTestEnv(t)
	cur, err := officialtemplates.RefFor("kiro", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	importOfficial(t, te, cur)
	first := te.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-keep"})
	// Another base image gives another official name, which the store does
	// not have.
	te.setSettings(func(s *config.Settings) { s.Templates.BaseImage = "registry.example.com/sandpit/base:7" })
	again := te.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-keep"})
	if again.ID != first.ID || again.Template.Ref != cur {
		t.Fatalf("reuse gave %s with %+v, want %s with %s", again.ID, again.Template, first.ID, cur)
	}
	if total, _ := te.m.Counts(); total != 1 {
		t.Fatalf("%d sandboxes", total)
	}
	// A new sandbox needs the new template.
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-new"})
	wantCode(t, err, CodeNotFound)
}

// A create with a new worktree that needs a missing official template
// fails before git makes the worktree and the branch. A worktree that
// exists keeps the reuse of its sandbox.
func TestOfficialTemplateWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	te := newTestEnv(t)
	repo := workspaceDir(t, "my-app")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q", "-b", "main")
	git("-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first")
	wt := repo + ".worktrees/feature-k"

	_, err := te.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "feature-k"})
	wantCode(t, err, CodeNotFound)
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Errorf("the refused create made the worktree: %v", err)
	}
	if b := git("branch", "--list", "feature-k"); b != "" {
		t.Errorf("the refused create made the branch: %q", b)
	}
	// A bad branch name gives its own error.
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "bad..name"})
	wantCode(t, err, CodeInvalid)

	cur, err := officialtemplates.RefFor("kiro", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	importOfficial(t, te, cur)
	first := te.create(CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "feature-k"})
	if first.Workspace != wt {
		t.Fatalf("workspace %q", first.Workspace)
	}
	// After an upgrade (here: another base image), the worktree and its
	// sandbox stay usable.
	te.setSettings(func(s *config.Settings) { s.Templates.BaseImage = "registry.example.com/sandpit/base:7" })
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "feature-k"})); o.Sandbox.ID != first.ID {
		t.Fatalf("no reuse for the worktree: %s, want %s", o.Sandbox.ID, first.ID)
	}
	// A new worktree needs the new template.
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "feature-n"})
	wantCode(t, err, CodeNotFound)
	if _, err := os.Lstat(repo + ".worktrees/feature-n"); !os.IsNotExist(err) {
		t.Errorf("the refused create made the worktree: %v", err)
	}
}
