package sandbox

import (
	"context"
	"os"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// fakeStackVM is a fake microVM driver that can start a sandbox from two
// disks when the sandbox has at most maxMounts mounts.
type fakeStackVM struct {
	*fakeVM
	maxMounts int
}

func (d fakeStackVM) StacksDisks(mounts int) bool { return mounts <= d.maxMounts }

func (d fakeStackVM) BuildLayersDisk(ctx context.Context, base string, layers []templates.Layer, dst string) error {
	if _, err := os.Stat(base); err != nil {
		return err
	}
	return d.BuildDisk(ctx, layers, dst)
}

// TestLayersDiskStart checks that the sandboxes of two agent templates get
// the shared base disk and the layers disk of their own template. A sandbox
// with more mounts than the driver allows with the second disk gets one disk
// with all the layers, and so does the sandbox of a driver that cannot start
// from two disks, for example a plug-in.
func TestLayersDiskStart(t *testing.T) {
	vm := fakeStackVM{newFakeVM(), 1}
	plug := newFakeVM()
	plug.name = "plug"
	plug.check = backend.Check{Name: "plug", Available: true}
	oe := newOfficialEnv(t, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{backendGVisor: te.drv, vm.name: vm, "plug": plug}
	})
	start := func(req CreateRequest) *Sandbox {
		t.Helper()
		req.Start = true
		sb := oe.create(req)
		if sb.State != StateRunning {
			t.Fatalf("state %s: %s", sb.State, sb.Error)
		}
		return sb
	}
	kiro := start(CreateRequest{Agent: "kiro", Workspace: workspaceDir(t, "a"), Backend: vm.name})
	img := vm.spec(kiro.ID).Image
	got, err := oe.tpl.Get(kiro.Template.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if n := vm.builds.Load(); n != 2 || got.LayersDisk == "" || img.LayersDisk != got.LayersDisk || img.BaseDisk != got.BaseDisk || img.RootfsDir != "" {
		t.Fatalf("%d builds, spec image %+v, template %+v", n, img, got)
	}
	open := start(CreateRequest{Agent: "opencode", Workspace: workspaceDir(t, "b"), Backend: vm.name})
	if o := vm.spec(open.ID).Image; vm.builds.Load() != 3 || o.BaseDisk != img.BaseDisk || o.LayersDisk == "" || o.LayersDisk == img.LayersDisk {
		t.Fatalf("%d builds, spec image %+v, the first one %+v", vm.builds.Load(), o, img)
	}

	// Two mounts are too many for the second disk.
	extra := workspaceDir(t, "extra")
	more := start(CreateRequest{
		Agent: "kiro", Workspace: workspaceDir(t, "c"), Backend: vm.name,
		Mounts: []backend.Mount{{Source: extra, Destination: guestPath(extra), ReadOnly: true}},
	})
	spec := vm.spec(more.ID)
	if n := vm.builds.Load(); n != 4 || len(spec.Mounts) != 2 || spec.Image.LayersDisk != "" || spec.Image.BaseDisk == "" || spec.Image.BaseDisk == img.BaseDisk {
		t.Errorf("%d builds, %d mounts, spec image %+v", n, len(spec.Mounts), spec.Image)
	}
	// The running sandbox of the template keeps its disks.
	for _, p := range []string{img.BaseDisk, img.LayersDisk} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}

	other := start(CreateRequest{Agent: "opencode", Workspace: workspaceDir(t, "d"), Backend: "plug"})
	if o := plug.spec(other.ID).Image; plug.builds.Load() != 1 || o.LayersDisk != "" || o.BaseDisk == "" || o.BaseDisk == img.BaseDisk {
		t.Errorf("a driver with one disk: %d builds, spec image %+v", plug.builds.Load(), o)
	}
}

// TestLayersDiskKitMounts checks templateArtefact with the mounts that a
// start adds after the first check, for example for kits.
func TestLayersDiskKitMounts(t *testing.T) {
	vm := fakeStackVM{newFakeVM(), 1}
	oe := newOfficialEnv(t, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{vm.name: vm}
	})
	sb := oe.create(CreateRequest{Agent: "kiro", Workspace: workspaceDir(t, "a"), Backend: vm.name})
	tpl, err := oe.tpl.Get(sb.Template.Digest)
	if err != nil || tpl.LayersDisk == "" {
		t.Fatalf("template %+v, %v", tpl, err)
	}
	e, xerr := oe.mi.lookup(sb.ID)
	if xerr != nil {
		t.Fatal(xerr)
	}
	for mounts, one := range []bool{false, false, true, true} {
		got, err := oe.mi.templateArtefact(bg, e, vm, tpl, mounts, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		if (got.LayersDisk == "") != one || got.BaseDisk == "" {
			t.Errorf("%d mounts: disks %q and %q", mounts, got.BaseDisk, got.LayersDisk)
		}
	}
	if n := vm.builds.Load(); n != 3 {
		t.Errorf("%d builds, want 3", n)
	}
}
