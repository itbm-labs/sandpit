package sandbox

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// fakeVM is a fake microVM driver: the fake driver with the name libkrun,
// a base disk (backend.DiskImager), the disk limit of the disk device
// (backend.DeviceDiskLimit) and a builder of base disks
// (templates.DiskBuilder). As the real driver, it unpacks no layers.
type fakeVM struct {
	*fakeDriver
	builds atomic.Int32
	// buildErr fails BuildDisk. buildBlock makes BuildDisk wait until it
	// closes or the context ends. Both are guarded by fakeDriver.mu.
	buildErr   error
	buildBlock chan struct{}
	// buildStarted gets one value when BuildDisk starts, if there is room.
	buildStarted chan struct{}
}

func newFakeVM() *fakeVM {
	d := newFakeDriver()
	d.name = backendLibkrun
	d.check = backend.Check{Name: backendLibkrun, Available: true}
	return &fakeVM{fakeDriver: d, buildStarted: make(chan struct{}, 1)}
}

func (d *fakeVM) UsesBaseDisk() bool    { return true }
func (d *fakeVM) DeviceDiskLimit() bool { return true }

func (d *fakeVM) UnpackLayers(context.Context, []string, string) error {
	return errors.New("the microVM driver unpacks no layers")
}

// BuildDisk writes a short mark into dst. It does not change the length
// of dst, as the store requires.
func (d *fakeVM) BuildDisk(ctx context.Context, layers []templates.Layer, dst string) error {
	d.builds.Add(1)
	select {
	case d.buildStarted <- struct{}{}:
	default:
	}
	d.mu.Lock()
	err, block := d.buildErr, d.buildBlock
	d.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	if len(layers) == 0 {
		return errors.New("no layers")
	}
	f, err := os.OpenFile(dst, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte("fake ext4"), 1024); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// setCheck sets the check result of the driver and drops the cached check
// of the manager.
func (te *testEnv) setCheck(d *fakeDriver, c backend.Check) {
	d.mu.Lock()
	d.check = c
	d.mu.Unlock()
	te.mi.checkMu.Lock()
	delete(te.mi.checks, d.name)
	te.mi.checkMu.Unlock()
}

// newHostVM returns a microVM fake with the name of the microVM backend of
// the host: libkrun on Linux, vz on macOS and openvmm on Windows.
func newHostVM() *fakeVM {
	vm := newFakeVM()
	vm.name = microVMBackend(hostOS)
	vm.check.Name = vm.name
	return vm
}

// withVM gives the manager the gVisor fake and the microVM fake vm.
func withVM(vm *fakeVM) envOpt {
	return func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{backendGVisor: te.drv, vm.name: vm}
	}
}

// TestBackendSelection checks auto, the aliases microvm and krun, the error
// of a backend of another system, and DefaultBackend.
func TestBackendSelection(t *testing.T) {
	vm := newHostVM()
	vmName := vm.name
	te := newTestEnv(t, withVM(vm))
	tpl := "oci-layout:" + te.layout + ":shell"
	ws := func(name string) string { return workspaceDir(t, name) }

	// auto selects the microVM backend when its check passes.
	if got := te.m.DefaultBackend(bg); got != vmName {
		t.Fatalf("default backend %q, want %s", got, vmName)
	}
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws("a"), Template: tpl})
	if sb.Backend != vmName || len(sb.Limited) != 0 {
		t.Fatalf("auto: backend %q, limited %v", sb.Backend, sb.Limited)
	}
	aliases := []string{"microvm", vmName}
	if vmName == backendLibkrun {
		aliases = append(aliases, "krun")
	}
	for _, alias := range aliases {
		sb := te.create(CreateRequest{Agent: "shell", Workspace: ws(alias), Template: tpl, Backend: alias})
		if sb.Backend != vmName {
			t.Errorf("%s: backend %q", alias, sb.Backend)
		}
	}
	te.setSettings(func(s *config.Settings) { s.Backend = "microvm" })
	if got := te.m.DefaultBackend(bg); got != vmName {
		t.Errorf("default backend for the setting microvm: %q", got)
	}
	te.setSettings(func(s *config.Settings) { s.Backend = "gvisor" })
	if got := te.m.DefaultBackend(bg); got != backendGVisor {
		t.Errorf("default backend for the setting gvisor: %q", got)
	}
	te.setSettings(func(s *config.Settings) { s.Backend = "auto" })

	// auto selects gVisor when the check of the microVM backend
	// fails. An explicit microvm gives the reason of the check.
	te.setCheck(vm.fakeDriver, backend.Check{Name: vmName, Reason: "/dev/kvm does not exist"})
	if got := te.m.DefaultBackend(bg); got != backendGVisor {
		t.Fatalf("default backend with no KVM: %q", got)
	}
	sb = te.create(CreateRequest{Agent: "shell", Workspace: ws("b"), Template: tpl})
	if sb.Backend != backendGVisor {
		t.Fatalf("auto with no KVM: backend %q", sb.Backend)
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: ws("c"), Template: tpl, Backend: "microvm"})
	if e := wantCode(t, err, CodeUnavailable); e.Message != "the "+vmName+" backend does not work on this host" || e.Hint != "/dev/kvm does not exist" {
		t.Errorf("microvm with no KVM: %+v", e)
	}

	// When no backend works, auto selects gVisor, and the create tells why.
	te.setCheck(te.drv, backend.Check{Name: backendGVisor, Reason: "runsc is not installed"})
	if got := te.m.DefaultBackend(bg); got != backendGVisor {
		t.Errorf("default backend with no working backend: %q", got)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: ws("d"), Template: tpl})
	if e := wantCode(t, err, CodeUnavailable); e.Message != "the gvisor backend does not work on this host" {
		t.Errorf("auto with no working backend: %+v", e)
	}

	// A backend of another system.
	other, otherOS := backendVZ, "darwin"
	want := "the vz backend (Virtualization.framework) needs macOS"
	if hostOS == "darwin" {
		other, otherOS = backendOpenVMM, "windows"
		want = "the openvmm backend needs Windows"
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: ws("e"), Template: tpl, Backend: other})
	if e := wantCode(t, err, CodeUnavailable); e.Message != want || !strings.Contains(e.Hint, vmName) {
		t.Errorf("%s on %s: %+v", other, hostOS, e)
	}
	if hostOS == "linux" && !strings.Contains(wantCode(t, err, CodeUnavailable).Hint, "libkrun or gvisor") {
		t.Errorf("vz on Linux: %v", err)
	}
	old := hostOS
	t.Cleanup(func() { hostOS = old })
	hostOS = otherOS
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Template: tpl, Backend: other})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, `unknown backend "`+other+`"`) {
		t.Errorf("%s on %s with no driver: %+v", other, otherOS, e)
	}
	hostOS = old
	if xerr := backendOSError(backendLibkrun, "darwin"); xerr == nil || xerr.Message != "the libkrun backend needs Linux" || !strings.Contains(xerr.Hint, "vz") {
		t.Errorf("libkrun on macOS: %+v", xerr)
	}
	if xerr := backendOSError(backendGVisor, "windows"); xerr == nil || xerr.Code != CodeUnavailable {
		t.Errorf("gvisor on Windows: %+v", xerr)
	}
	for _, name := range []string{backendLibkrun, backendGVisor, "other"} {
		if xerr := backendOSError(name, "linux"); xerr != nil {
			t.Errorf("%s on Linux: %+v", name, xerr)
		}
	}
	if microVMBackend("darwin") != backendVZ || microVMBackend("linux") != backendLibkrun {
		t.Error("microVMBackend")
	}
}

// TestMicroVMStart checks a sandbox of a microVM driver: the pull makes
// only the base disk, the start gets the base disk in the spec, and a
// second sandbox of the template shares the disk.
func TestMicroVMStart(t *testing.T) {
	vm := newFakeVM()
	te := newTestEnv(t, withVM(vm))
	tpl := "oci-layout:" + te.layout + ":shell"
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "a"), Template: tpl, Backend: backendLibkrun, Start: true})
	if sb.State != StateRunning {
		t.Fatalf("state %s: %s", sb.State, sb.Error)
	}
	if n := vm.builds.Load(); n != 1 {
		t.Fatalf("%d disk builds", n)
	}
	got, err := te.tpl.Get(sb.Template.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if got.BaseDisk == "" || got.RootfsDir != "" || got.BaseDiskBytes <= 0 {
		t.Fatalf("template after a microVM pull: %+v", got)
	}
	spec := vm.spec(sb.ID)
	if spec.Image.BaseDisk != got.BaseDisk || spec.Image.RootfsDir != "" {
		t.Fatalf("spec image %+v, want the base disk %s", spec.Image, got.BaseDisk)
	}

	// A second sandbox shares the base disk: no second build.
	sb2 := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "b"), Template: tpl, Backend: backendLibkrun, Start: true})
	if n := vm.builds.Load(); n != 1 || vm.spec(sb2.ID).Image.BaseDisk != got.BaseDisk {
		t.Fatalf("second sandbox: %d builds, image %+v", n, vm.spec(sb2.ID).Image)
	}

	// A gVisor sandbox of the same template unpacks the root file system
	// at its start, and gets no base disk.
	sb3 := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "c"), Template: tpl, Backend: backendGVisor, Start: true})
	if sb3.State != StateRunning {
		t.Fatalf("gVisor sandbox: state %s: %s", sb3.State, sb3.Error)
	}
	g := te.drv.spec(sb3.ID)
	if g.Image.RootfsDir == "" || g.Image.BaseDisk != "" {
		t.Fatalf("gVisor spec image %+v", g.Image)
	}
	if got, _ := te.tpl.Get(sb.Template.Digest); got.RootfsDir == "" || got.BaseDisk == "" {
		t.Fatalf("template after the gVisor start: %+v", got)
	}
}

// TestMicroVMTemplatePull checks the artefacts of a template pull: the
// default backend decides.
func TestMicroVMTemplatePull(t *testing.T) {
	vm := newFakeVM()
	te := newTestEnv(t, withVM(vm))
	op := te.mustOp(te.m.PullTemplate(bg, "oci-layout:"+te.layout+":claude"))
	if op.Template == nil || op.Template.BaseDisk == "" || op.Template.RootfsDir != "" {
		t.Fatalf("pull with the default backend libkrun: %+v", op.Template)
	}
	te.setSettings(func(s *config.Settings) { s.Backend = backendGVisor })
	op = te.mustOp(te.m.PullTemplate(bg, "oci-layout:"+te.layout+":codex"))
	if op.Template == nil || op.Template.RootfsDir == "" || op.Template.BaseDisk != "" {
		t.Fatalf("pull with the default backend gvisor: %+v", op.Template)
	}
	if n := vm.builds.Load(); n != 1 {
		t.Fatalf("%d disk builds", n)
	}
}

// TestMicroVMDiskBuildFails checks the start of a microVM sandbox whose
// template has only a root file system, when the disk build fails, and
// then when it works.
func TestMicroVMDiskBuildFails(t *testing.T) {
	vm := newFakeVM()
	te := newTestEnv(t, withVM(vm))
	tpl := "oci-layout:" + te.layout + ":shell"
	// The gVisor sandbox pulls the template with a root file system only.
	te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "g"), Template: tpl, Backend: backendGVisor})
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "v"), Template: tpl, Backend: backendLibkrun})
	if n := vm.builds.Load(); n != 0 {
		t.Fatalf("%d disk builds before the start", n)
	}
	vm.mu.Lock()
	vm.buildErr = errors.New("the builder VM did not start")
	vm.mu.Unlock()
	_, err := te.m.Start(bg, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the failed start", func() bool { return te.get(sb.Name).State == StateError })
	if e := te.get(sb.Name).Error; !strings.Contains(e, "cannot make the base disk of the template") || !strings.Contains(e, "the builder VM did not start") {
		t.Fatalf("error %q", e)
	}
	if vm.startCount(sb.ID) != 0 {
		t.Fatal("the driver started a sandbox with no base disk")
	}
	vm.mu.Lock()
	vm.buildErr = nil
	vm.mu.Unlock()
	te.mustOp(te.m.Start(bg, sb.Name))
	if spec := vm.spec(sb.ID); spec.Image.BaseDisk == "" {
		t.Fatalf("spec image %+v", spec.Image)
	}
}

// TestMicroVMDiskBuildRemove checks that a forced remove stops a disk
// build at a start.
func TestMicroVMDiskBuildRemove(t *testing.T) {
	vm := newFakeVM()
	te := newTestEnv(t, withVM(vm))
	tpl := "oci-layout:" + te.layout + ":shell"
	te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "g"), Template: tpl, Backend: backendGVisor})
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "v"), Template: tpl, Backend: backendLibkrun})
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	vm.mu.Lock()
	vm.buildBlock = block
	vm.mu.Unlock()
	start, err := te.m.Start(bg, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-vm.buildStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("the disk build did not start")
	}
	te.mustOp(te.m.Remove(bg, sb.Name, true))
	if o := te.wait(start); o.State != OpFailed || o.Err == nil || !strings.Contains(o.Err.Message, "was not made") {
		t.Fatalf("start operation %+v", o)
	}
	if _, err := te.m.Get(bg, sb.Name); err == nil {
		t.Fatal("the sandbox is still there")
	}
}

// TestDeviceDiskLimit checks that the manager does not stop a sandbox of a
// DeviceDiskLimit driver at the disk limit, and does not refuse its start.
func TestDeviceDiskLimit(t *testing.T) {
	vm := newFakeVM()
	te := newTestEnv(t, withVM(vm))
	tpl := "oci-layout:" + te.layout + ":shell"
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "v"), Template: tpl, Backend: backendLibkrun,
		Resources: backend.Resources{DiskBytes: 64 << 20}})
	// The blocks of the file system metadata can make the usage a little
	// larger than the size of the disk device.
	vm.setUsage(sb.ID, 64<<20+4096)
	te.mustOp(te.m.Start(bg, sb.Name))
	time.Sleep(10 * te.mi.diskInterval)
	if s := te.get(sb.Name); s.State != StateRunning || s.Error != "" {
		t.Fatalf("state %s: %s", s.State, s.Error)
	}
	vm.mu.Lock()
	stops := len(vm.stops)
	vm.mu.Unlock()
	if stops != 0 {
		t.Fatalf("%d stops", stops)
	}
	if !deviceDiskLimit(vm) || deviceDiskLimit(te.drv) {
		t.Error("deviceDiskLimit")
	}
}

// TestMicroVMDockerDir checks that a create refuses a mount over the
// Docker folder of a microVM guest. The gVisor backend and a microVM
// sandbox with no Docker Engine accept it.
func TestMicroVMDockerDir(t *testing.T) {
	vm := newFakeVM()
	te := newTestEnv(t, withVM(vm))
	tpl := "oci-layout:" + te.layout + ":shell"
	src := workspaceDir(t, "data")
	for _, dst := range []string{"/var/lib/docker", "/var/lib", "/var"} {
		_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "v"), Template: tpl, Backend: backendLibkrun,
			Mounts: []backend.Mount{{Source: src, Destination: dst}}})
		if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "would hide the Docker folder /var/lib/docker") {
			t.Errorf("%s: %+v", dst, e)
		}
	}
	if xerr := checkDockerDir(nil, []string{"/var/lib/docker"}); xerr == nil || !strings.Contains(xerr.Message, "shadow folder") {
		t.Errorf("shadow over the Docker folder: %+v", xerr)
	}
	if xerr := checkDockerDir([]backend.Mount{{Destination: "/var/lib/docker/x"}, {Destination: "/srv"}}, []string{"/home/me/src/node_modules"}); xerr != nil {
		t.Errorf("paths in or beside the Docker folder: %+v", xerr)
	}
	mounts := []backend.Mount{{Source: src, Destination: "/var/lib/docker"}}
	gws := workspaceDir(t, "g")
	g := te.create(CreateRequest{Agent: "shell", Workspace: gws, Template: tpl, Backend: backendGVisor, Mounts: mounts})
	// A create that reuses the gVisor sandbox is not refused, also when
	// the backend of the request (auto) is now libkrun.
	if re := te.create(CreateRequest{Agent: "shell", Workspace: gws, Template: tpl, Mounts: mounts}); re.ID != g.ID || re.Backend != backendGVisor {
		t.Fatalf("reuse: sandbox %s on %s, want %s on gvisor", re.ID, re.Backend, g.ID)
	}
	te.setSettings(func(s *config.Settings) { off := false; s.Docker = &off })
	te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "n"), Template: tpl, Backend: backendLibkrun, Mounts: mounts})
	if total, _ := te.m.Counts(); total != 2 {
		t.Fatalf("%d sandboxes", total)
	}
}
