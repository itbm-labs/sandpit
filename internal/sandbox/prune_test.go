package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// moveShellTag points the tag "shell" of the test layout at a new image.
func moveShellTag(t *testing.T, te *testEnv) {
	t.Helper()
	lp, err := layout.Write(te.layout, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	img := testImage(t, map[string]string{templates.LabelAgentName: "shell", "version": "2"}, "")
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "shell"})); err != nil {
		t.Fatal(err)
	}
}

// A template whose tag moved while a sandbox used it goes when the sandbox
// goes. The new template of the tag stays.
func TestRemovePrunesDanglingTemplate(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "prune")})
	old, err := te.tpl.Get(sb.Template.Digest)
	if err != nil {
		t.Fatal(err)
	}
	moveShellTag(t, te)
	o := te.mustOp(te.m.PullTemplate(bg, sb.Template.Ref))
	if o.Template == nil || o.Template.Digest == old.Digest {
		t.Fatalf("pull of the moved tag: %+v", o.Template)
	}
	newDigest := o.Template.Digest
	if got, err := te.tpl.Get(old.ID); err != nil || len(got.Refs) != 0 {
		t.Fatalf("the used old template = %+v, %v", got, err)
	}

	te.mustOp(te.m.Remove(bg, sb.Name, false))
	eventually(t, "the dangling template goes", func() bool {
		_, err := te.tpl.Get(old.ID)
		return errors.Is(err, templates.ErrNotFound)
	})
	if _, err := os.Stat(old.RootfsDir); !os.IsNotExist(err) {
		t.Errorf("the root file system of the old template stays: %v", err)
	}
	if _, err := te.tpl.Get(newDigest); err != nil {
		t.Errorf("the new template of the tag: %v", err)
	}
}

// The composed image of the kits goes when the last sandbox that uses it
// goes. The kit stays. While a recreate or an import runs, the images stay.
func TestRemovePrunesKitImage(t *testing.T) {
	te := newTestEnv(t)
	ref := writeGrantKitLayout(t)
	a := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "kit-a"), Kits: []kits.RefArgs{{Ref: ref}}})
	b := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "kit-b"), Kits: []kits.RefArgs{{Ref: ref}}})
	if a.ID == b.ID || a.Template.Digest != b.Template.Digest {
		t.Fatalf("two sandboxes with the same kits: %+v, %+v", a.Template, b.Template)
	}
	img, err := te.tpl.Get(a.Template.Digest)
	if err != nil || img.Kit == nil || !img.Kit.Composed {
		t.Fatalf("composed image = %+v, %v", img, err)
	}

	// b still uses the image. The prune runs in the background after a
	// remove; the test runs it again to know that it ran.
	te.mustOp(te.m.Remove(bg, a.Name, false))
	te.mi.pruneTemplates()
	if _, err := te.tpl.Get(img.Digest); err != nil {
		t.Fatalf("the image went while a sandbox uses it: %v", err)
	}

	// A recreate and an import hold the images.
	setOp := func(kind string, state OpState) {
		te.mi.opMu.Lock()
		defer te.mi.opMu.Unlock()
		te.mi.ops["op-image"] = &Operation{ID: "op-image", Kind: kind, State: state}
	}
	setOp(OpRecreate, OpRunning)
	te.mustOp(te.m.Remove(bg, b.Name, false))
	for _, kind := range []string{OpRecreate, OpSandboxImport} {
		setOp(kind, OpRunning)
		te.mi.pruneTemplates()
		if _, err := te.tpl.Get(img.Digest); err != nil {
			t.Fatalf("the image went while %s runs: %v", kind, err)
		}
	}
	setOp(OpSandboxImport, OpSucceeded)

	te.mi.pruneTemplates()
	if _, err := te.tpl.Get(img.Digest); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("the image of removed sandboxes stays: %v", err)
	}
	if _, err := os.Stat(img.RootfsDir); !os.IsNotExist(err) {
		t.Errorf("the root file system of the image stays: %v", err)
	}
	if got := te.tpl.Kits(); len(got) != 1 {
		t.Errorf("kits after the prune: %d, want 1", len(got))
	}
	// A new sandbox with the same kits makes the image again.
	c := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "kit-c"), Kits: []kits.RefArgs{{Ref: ref}}})
	if c.Template.Digest != img.Digest {
		t.Errorf("new image %s, want %s", c.Template.Digest, img.Digest)
	}
	if _, err := te.tpl.Get(img.Digest); err != nil {
		t.Errorf("the image of a new sandbox: %v", err)
	}
}

// At start, the manager removes the templates that an earlier daemon left
// with no reference, when no sandbox uses them. Templates with a reference
// stay, also when no sandbox uses them.
func TestStartPrunesDanglingTemplate(t *testing.T) {
	te := newTestEnv(t)
	ref := "oci-layout:" + te.layout + ":shell"
	other := "oci-layout:" + te.layout + ":codex"
	tOther, err := te.tpl.Pull(context.Background(), other, nil)
	if err != nil {
		t.Fatal(err)
	}
	old, err := te.tpl.Pull(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	// A sandbox of the earlier daemon used the old template when its tag
	// moved.
	te.tpl.SetInUse(func(string) bool { return true })
	moveShellTag(t, te)
	if _, err := te.tpl.Pull(context.Background(), ref, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := te.tpl.Get(old.ID); err != nil || len(got.Refs) != 0 {
		t.Fatalf("old template = %+v, %v", got, err)
	}

	te.open(te.options())
	eventually(t, "the dangling template goes", func() bool {
		_, err := te.tpl.Get(old.ID)
		return errors.Is(err, templates.ErrNotFound)
	})
	if _, err := te.tpl.Get(tOther.ID); err != nil {
		t.Errorf("a template with a reference: %v", err)
	}
	if _, err := te.tpl.Get(ref); err != nil {
		t.Errorf("the new template of the tag: %v", err)
	}
}

// An extra folder that the CLI sends with its links is mounted at that
// path, from its real folder.
func TestLinkedExtraMount(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "app")
	lib := workspaceDir(t, "lib")
	link := filepath.Join(t.TempDir(), "lib-link")
	if err := os.Symlink(lib, link); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(lib)
	if err != nil {
		t.Fatal(err)
	}
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Mounts: []backend.Mount{{Source: link, Destination: link}}})
	if len(sb.Mounts) != 2 || sb.Mounts[1] != (backend.Mount{Source: real, Destination: link}) {
		t.Fatalf("mounts %+v", sb.Mounts)
	}
}

// TestPruneTemplates checks the prune that the user asks for.
func TestPruneTemplates(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "prune")})
	used := sb.Template.Digest

	// The tag moves. No sandbox uses the new template.
	moveShellTag(t, te)
	free := te.mustOp(te.m.PullTemplate(bg, sb.Template.Ref)).Template.Digest
	res, err := te.m.PruneTemplates(bg, TemplatePrune{})
	if err != nil || len(res.Templates) != 0 {
		t.Fatalf("prune = %+v, %v", res, err)
	}
	dry, err := te.m.PruneTemplates(bg, TemplatePrune{All: true, DryRun: true})
	if err != nil || len(dry.Templates) != 1 || dry.Templates[0].Digest != free || dry.FreedBytes <= 0 {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}

	// A create can use a template before the sandbox records it.
	e, xerr := te.mi.lookup(sb.ID)
	if xerr != nil {
		t.Fatal(xerr)
	}
	te.mi.update(e, func(s *Sandbox) { s.State = StateCreating })
	_, err = te.m.PruneTemplates(bg, TemplatePrune{All: true})
	wantCode(t, err, CodeConflict)
	te.mi.update(e, func(s *Sandbox) { s.State = StateRunning })

	res, err = te.m.PruneTemplates(bg, TemplatePrune{All: true})
	if err != nil || len(res.Templates) != 1 || res.Templates[0].Digest != free || res.FreedBytes != dry.FreedBytes {
		t.Errorf("prune = %+v, %v, dry run %+v", res, err, dry)
	}
	if _, err := te.tpl.Get(used); err != nil {
		t.Errorf("the template of the sandbox: %v", err)
	}
	if n, ok := te.m.TemplateLeftovers(); n != 0 || !ok {
		t.Errorf("%d leftover bytes, %v", n, ok)
	}
	_, usage := te.m.DiskUsage(bg)
	if len(usage) != 1 || usage[0].State != StateRunning || usage[0].Limit != sb.Resources.DiskBytes || usage[0].LastUsedAt.IsZero() {
		t.Errorf("disk usage %+v", usage)
	}
}
