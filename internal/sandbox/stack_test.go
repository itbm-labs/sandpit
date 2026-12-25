package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
)

// fakeStacker is a fake of the gVisor driver that unpacks into several
// folders and starts from them.
type fakeStacker struct{ *fakeDriver }

func (fakeStacker) StacksRootfs() bool { return true }

func (d fakeStacker) UnpackStack(ctx context.Context, folders []unpack.Folder, _ string) error {
	for _, f := range folders {
		if len(f.Layers) > 0 {
			if err := d.UnpackLayers(ctx, f.Layers, f.Dir); err != nil {
				return err
			}
		}
	}
	return nil
}

// TestStackedRootfs checks the root file system that each driver gets when
// the templates share their layers: the gVisor driver gets the folders of
// the layers, and a driver that needs one folder gets one.
func TestStackedRootfs(t *testing.T) {
	plug := newFakeDriver()
	plug.name = "plug"
	plug.check = backend.Check{Name: "plug", Available: true}
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		drv := fakeStacker{te.drv}
		tpl, err := templates.Open(filepath.Join(te.paths.DataDir, "stacked"), drv)
		if err != nil {
			t.Fatal(err)
		}
		te.tpl, o.Templates = tpl, tpl
		o.Drivers = map[string]backend.Driver{backendGVisor: drv, "plug": plug}
	})
	tpl := "oci-layout:" + te.layout + ":shell"
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "a"), Template: tpl, Backend: backendGVisor, Start: true})
	if sb.State != StateRunning {
		t.Fatalf("state %s: %s", sb.State, sb.Error)
	}
	got, err := te.tpl.Get(sb.Template.Digest)
	if err != nil {
		t.Fatal(err)
	}
	img := te.drv.spec(sb.ID).Image
	if len(got.RootfsDirs) == 0 || got.RootfsDir != "" || !slices.Equal(img.RootfsDirs, got.RootfsDirs) || img.RootfsDir != "" || !slices.Equal(img.Rootfs(), got.Rootfs()) {
		t.Fatalf("spec image %+v, template folders %v", img, got.RootfsDirs)
	}

	// The template has no folder with all the layers, so the start of the
	// other driver makes it. The folders of the layers stay.
	sb2 := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "b"), Template: tpl, Backend: "plug", Start: true})
	if sb2.State != StateRunning {
		t.Fatalf("state %s: %s", sb2.State, sb2.Error)
	}
	got2, err := te.tpl.Get(sb.Template.Digest)
	if err != nil {
		t.Fatal(err)
	}
	img = plug.spec(sb2.ID).Image
	if got2.RootfsDir == "" || img.RootfsDir != got2.RootfsDir || len(img.RootfsDirs) != 0 || !slices.Equal(got2.RootfsDirs, got.RootfsDirs) {
		t.Fatalf("spec image %+v, template %+v", img, got2)
	}
	for _, d := range got.RootfsDirs {
		if _, err := os.Stat(d); errors.Is(err, os.ErrNotExist) {
			t.Errorf("the folder %s is gone", d)
		}
	}

	// A pull makes the root file system for the default backend.
	op := te.mustOp(te.m.PullTemplate(bg, "oci-layout:"+te.layout+":codex"))
	if op.Template == nil || op.Template.RootfsDir != "" || len(op.Template.RootfsDirs) == 0 {
		t.Errorf("a pull with the gVisor driver: %+v", op.Template)
	}
	te.setSettings(func(s *config.Settings) { s.Backend = "plug" })
	op = te.mustOp(te.m.PullTemplate(bg, "oci-layout:"+te.layout+":claude"))
	if op.Template == nil || op.Template.RootfsDir == "" || len(op.Template.RootfsDirs) != 0 {
		t.Errorf("a pull with a driver that needs one folder: %+v", op.Template)
	}
}
