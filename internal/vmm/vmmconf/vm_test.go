package vmmconf

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/hosttest"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

func sampleKrun(dir string) *Config {
	data := filepath.Join(dir, "data/sandboxes/0123456789ab")
	return &Config{
		Version:    Version,
		SandboxID:  "0123456789ab",
		Hostname:   "demo-app",
		RuntimeDir: filepath.Join(dir, "run/sb/0123456789ab"),
		DataDir:    data,
		InitPath:   hosttest.Path("/usr/lib/sandpit/sandpit-init"),
		Plan:       userns.Plan{Rootless: true, HostUID: 1000, HostGID: 1000},
		AgentUID:   1000,
		AgentGID:   1000,
		Kind:       KindLibkrun,
		VM: &VM{
			Libkrun:   hosttest.Path("/usr/lib/sandpit/libkrun.so.1"),
			Libkrunfw: hosttest.Path("/usr/lib/sandpit/libkrunfw.so.5"),
			CPUs:      2,
			MemoryMiB: 1024,
			BootDir:   filepath.Join(data, GuestFilesDir),
			Disks: []vmspec.Disk{
				{ID: "base", Path: filepath.Join(dir, "data/templates/disks/abc.img"), ReadOnly: true},
				{ID: "rw", Path: filepath.Join(data, "rw.img")},
			},
			Shares: []vmspec.Share{{Tag: "workspace", Path: hosttest.Path("/home/me/app")}},
			MAC:    "5a:94:ef:e4:0c:de",
		},
	}
}

func TestKrunRoundTrip(t *testing.T) {
	dir := t.TempDir()
	c := sampleKrun(shortRoot())
	c.VM.VsockPort = 2000
	c.VM.SeccompLog = true
	p := filepath.Join(dir, ConfigFile)
	if err := c.Write(p); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, c) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got.VM, c.VM)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind": "libkrun"`, `"vm": {`, `"memory_mib": 1024`, `"seccomp_log": true`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("vmm.json has no %s:\n%s", want, data)
		}
	}
	if runtime.GOOS == "windows" {
		return // The gVisor backend is only for Linux, and Validate refuses the paths of Windows.
	}
	// An old gVisor file has no kind and no vm section.
	g := sample(dir)
	if err := g.Write(p); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"kind"`) || strings.Contains(string(data), `"vm"`) {
		t.Errorf("a gVisor vmm.json has a kind or a vm section:\n%s", data)
	}
}

func TestValidateKind(t *testing.T) {
	dir := shortRoot()
	tests := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"unknown kind", func(c *Config) { c.Kind = "qemu" }, "unknown helper kind"},
		{"no vm", func(c *Config) { c.VM = nil }, "needs a vm section"},
		{"gvisor with vm", func(c *Config) { c.Kind = KindGVisor }, "has no vm section"},
		{"empty kind with vm", func(c *Config) { c.Kind = "" }, "has no vm section"},
		{"version", func(c *Config) { c.Version = 2 }, "version"},
		{"id", func(c *Config) { c.SandboxID = "x" }, "sandbox ID"},
		{"long host name", func(c *Config) { c.Hostname = strings.Repeat("a", 64) }, "host name"},
		{"relative runtime", func(c *Config) { c.RuntimeDir = "run" }, "runtime_dir"},
		{"no init", func(c *Config) { c.InitPath = "" }, "init_path"},
		{"relative libkrun", func(c *Config) { c.VM.Libkrun = "libkrun.so.1" }, "vm.libkrun"},
		{"no libkrunfw", func(c *Config) { c.VM.Libkrunfw = "" }, "vm.libkrunfw"},
		{"lower dir", func(c *Config) { c.LowerDirs = []string{hosttest.Path("/a")} }, "gVisor helper"},
		{"runsc", func(c *Config) { c.Runsc.Path = hosttest.Path("/usr/bin/runsc") }, "gVisor helper"},
		{"runsc flags", func(c *Config) { c.Runsc.ExtraFlags = []string{"--debug"} }, "gVisor helper"},
		{"no cgroups", func(c *Config) { c.NoCgroups = true }, "gVisor helper"},
		{"mounts", func(c *Config) { c.Mounts = sample(dir).Mounts }, "vm.shares"},
		{"shadows", func(c *Config) { c.Shadows = sample(dir).Shadows }, "vm.shares"},
		{"kernel", func(c *Config) { c.VM.Kernel = hosttest.Path("/boot/vmlinux") }, "vm.kernel"},
		{"mtu", func(c *Config) { c.MTU = 100 }, "MTU"},
		{"agent", func(c *Config) { c.AgentGID = -1 }, "agent"},
		{"cpus", func(c *Config) { c.VM.CPUs = 0 }, "CPUs"},
		{"memory", func(c *Config) { c.VM.MemoryMiB = 1 }, "memory"},
		{"boot dir", func(c *Config) { c.VM.BootDir = "guest-files" }, "boot_dir"},
		{"disk id", func(c *Config) { c.VM.Disks[0].ID = "A B" }, "disks[0]"},
		{"share tag", func(c *Config) { c.VM.Shares[0].Tag = "" }, "shares[0]"},
		{"mac", func(c *Config) { c.VM.MAC = "5A:94:EF:E4:0C:DE" }, "MAC"},
		{"gateway mac", func(c *Config) { c.VM.MAC = "5a:94:ef:e4:0c:dd" }, "gateway"},
		{"long socket", func(c *Config) { c.RuntimeDir = hosttest.Path("/") + strings.Repeat("r", 100) }, "too long"},
	}
	for _, tt := range tests {
		c := sampleKrun(dir)
		tt.change(c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
	good := []func(*Config){
		func(*Config) {},
		// A builder VM has no host name, no network card and one disk.
		func(c *Config) { c.Hostname, c.VM.MAC, c.VM.Shares, c.VM.Disks = "", "", nil, c.VM.Disks[1:] },
		func(c *Config) { c.Plan = userns.Plan{} },
	}
	for i, change := range good {
		c := sampleKrun(dir)
		change(c)
		if err := c.Validate(); err != nil {
			t.Errorf("good config %d: %v", i, err)
		}
	}
}

func TestVMSpec(t *testing.T) {
	dir := shortRoot()
	c := sampleKrun(dir)
	vm, err := c.VMSpec(7, 8)
	if err != nil {
		t.Fatal(err)
	}
	if vm.Agent.Port != guestproto.VsockPort || vm.Agent.Socket != filepath.Join(c.RuntimeDir, GuestDir, AgentSocket) {
		t.Errorf("agent %+v", vm.Agent)
	}
	if c.AgentSocketPath() != vm.Agent.Socket {
		t.Errorf("AgentSocketPath %q", c.AgentSocketPath())
	}
	if vm.Net == nil || vm.Net.FD != 7 || vm.Net.MAC != c.VM.MAC || vm.Net.Path != "" {
		t.Errorf("net %+v", vm.Net)
	}
	if vm.Console.FD != 8 || vm.InitPath != c.InitPath || vm.BootDir != c.VM.BootDir || vm.Kernel != "" {
		t.Errorf("vm %+v", vm)
	}
	if vm.Libkrun != c.VM.Libkrun || vm.Libkrunfw != c.VM.Libkrunfw || vm.CPUs != 2 || vm.MemoryMiB != 1024 {
		t.Errorf("vm %+v", vm)
	}
	if !reflect.DeepEqual(vm.Disks, c.VM.Disks) || !reflect.DeepEqual(vm.Shares, c.VM.Shares) {
		t.Errorf("disks %+v shares %+v", vm.Disks, vm.Shares)
	}
	// The description has its own lists.
	vm.Disks[0].ID = "changed"
	if c.VM.Disks[0].ID != "base" {
		t.Error("VMSpec shares the disk list with the configuration")
	}

	c.VM.VsockPort = 2000
	c.VM.MAC = ""
	vm, err = c.VMSpec(7, 0)
	if err != nil {
		t.Fatal(err)
	}
	if vm.Net != nil || vm.Agent.Port != 2000 || vm.Console.FD != 0 {
		t.Errorf("vm with no network: %+v", vm)
	}

	c = sampleKrun(dir)
	if _, err := c.VMSpec(5, 5); err == nil || !strings.Contains(err.Error(), "same descriptor") {
		t.Errorf("one descriptor for two devices: %v", err)
	}
	c.VM = nil
	if _, err := c.VMSpec(5, 6); err == nil {
		t.Error("VMSpec with no vm section")
	}
}

func TestKrunProbeResultOK(t *testing.T) {
	if !(KrunProbeResult{LandlockABI: 6}).OK() {
		t.Error("a good result is not OK")
	}
	for _, r := range []KrunProbeResult{{KVM: "x"}, {Libkrun: "x"}, {Config: "x"}, {Jail: "x"}} {
		if r.OK() {
			t.Errorf("%+v is OK", r)
		}
	}
}

// sampleVZ returns the configuration of a vz helper.
func sampleVZ(dir string) *Config {
	c := sampleKrun(dir)
	c.Kind = KindVZ
	c.VM.Libkrun, c.VM.Libkrunfw = "", ""
	c.VM.Kernel = hosttest.Path("/usr/local/lib/sandpit/Image")
	return c
}

func TestVZRoundTrip(t *testing.T) {
	c := sampleVZ(shortRoot())
	p := filepath.Join(t.TempDir(), ConfigFile)
	if err := c.Write(p); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, c) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got.VM, c.VM)
	}
	vm, err := got.VMSpec(7, 8)
	if err != nil {
		t.Fatal(err)
	}
	if vm.Kernel != c.VM.Kernel || vm.Libkrun != "" || vm.Libkrunfw != "" || vm.InitPath != c.InitPath {
		t.Errorf("vm %+v", vm)
	}
}

func TestValidateVZ(t *testing.T) {
	dir := shortRoot()
	tests := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"no vm", func(c *Config) { c.VM = nil }, "vz helper needs a vm section"},
		{"no kernel", func(c *Config) { c.VM.Kernel = "" }, "vm.kernel"},
		{"relative kernel", func(c *Config) { c.VM.Kernel = "Image" }, "vm.kernel"},
		{"libkrun", func(c *Config) { c.VM.Libkrun = hosttest.Path("/usr/lib/sandpit/libkrun.so.1") }, "libkrun helper"},
		{"libkrunfw", func(c *Config) { c.VM.Libkrunfw = hosttest.Path("/usr/lib/sandpit/libkrunfw.so.5") }, "libkrun helper"},
		{"seccomp log", func(c *Config) { c.VM.SeccompLog = true }, "seccomp"},
		{"runsc", func(c *Config) { c.Runsc.Platform = "systrap" }, "gVisor helper"},
		{"mounts", func(c *Config) { c.Mounts = sample(dir).Mounts }, "vm.shares"},
		{"small mtu", func(c *Config) { c.MTU = 1280 }, "MTU"},
		{"long host name", func(c *Config) { c.Hostname = strings.Repeat("a", 64) }, "host name"},
		{"no init", func(c *Config) { c.InitPath = "" }, "init_path"},
		{"agent", func(c *Config) { c.AgentUID = -1 }, "agent"},
		{"cpus", func(c *Config) { c.VM.CPUs = 0 }, "CPUs"},
		{"long socket", func(c *Config) { c.RuntimeDir = hosttest.Path("/") + strings.Repeat("r", 100) }, "too long"},
	}
	for _, tt := range tests {
		c := sampleVZ(dir)
		tt.change(c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
	good := []func(*Config){
		func(*Config) {},
		// A builder VM has no host name, no network card and one disk.
		func(c *Config) { c.Hostname, c.VM.MAC, c.VM.Shares, c.VM.Disks = "", "", nil, c.VM.Disks[1:] },
		func(c *Config) { c.MTU = 9000 },
	}
	for i, change := range good {
		c := sampleVZ(dir)
		change(c)
		if err := c.Validate(); err != nil {
			t.Errorf("good config %d: %v", i, err)
		}
	}
}

func TestVZProbeResultOK(t *testing.T) {
	if !(VZProbeResult{MacOS: "15.1"}).OK() {
		t.Error("a good result is not OK")
	}
	for _, r := range []VZProbeResult{{VZ: "x"}, {Config: "x"}, {Seatbelt: "x"}} {
		if r.OK() {
			t.Errorf("%+v is OK", r)
		}
	}
}

// shortRoot returns a short absolute folder for configurations that the
// test only validates: Validate does not open files, and a temporary
// folder on Windows is too long for the socket paths of a helper.
func shortRoot() string {
	return filepath.VolumeName(os.TempDir()) + string(filepath.Separator) + "sp"
}

// sampleOpenVMM returns the configuration of an openvmm helper. All paths
// are in dir, so that they are absolute on each system.
func sampleOpenVMM(dir string) *Config {
	c := sampleKrun(dir)
	c.Kind = KindOpenVMM
	c.InitPath = filepath.Join(dir, "lib", "sandpit-init")
	c.VM.Libkrun, c.VM.Libkrunfw = "", ""
	c.VM.Kernel = filepath.Join(dir, "lib", "guest", "vmlinux")
	c.VM.OpenVMM = filepath.Join(dir, "lib", "openvmm.exe")
	c.VM.Shares = []vmspec.Share{{Tag: "m0", Path: filepath.Join(dir, "src", "app")}}
	return c
}

func TestOpenVMMRoundTrip(t *testing.T) {
	c := sampleOpenVMM(shortRoot())
	p := filepath.Join(t.TempDir(), ConfigFile)
	if err := c.Write(p); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(data), `"openvmm": `) || !strings.Contains(string(data), `"kind": "openvmm"`) {
		t.Errorf("vmm.json %s %v", data, err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, c) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got.VM, c.VM)
	}
	// The network card is a vsock stream: no descriptor, even when the
	// caller gives one.
	vm, err := got.VMSpec(7, 0)
	if err != nil {
		t.Fatal(err)
	}
	if vm.Kernel != c.VM.Kernel || vm.Libkrun != "" || vm.InitPath != c.InitPath || vm.Net == nil ||
		!vm.Net.Stream || vm.Net.FD != 0 || vm.Net.Path != "" || vm.Net.MAC != c.VM.MAC ||
		vm.Agent.Port != guestproto.VsockPort || vm.Agent.Socket != c.AgentSocketPath() {
		t.Errorf("vm %+v net %+v", vm, vm.Net)
	}
	// A builder VM has no network card.
	c.VM.MAC = ""
	if vm, err := c.VMSpec(0, 0); err != nil || vm.Net != nil {
		t.Errorf("builder VM: %+v %v", vm, err)
	}
}

func TestValidateOpenVMM(t *testing.T) {
	dir := shortRoot()
	tests := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"no vm", func(c *Config) { c.VM = nil }, "openvmm helper needs a vm section"},
		{"no kernel", func(c *Config) { c.VM.Kernel = "" }, "vm.kernel"},
		{"relative kernel", func(c *Config) { c.VM.Kernel = "vmlinux" }, "vm.kernel"},
		{"no openvmm", func(c *Config) { c.VM.OpenVMM = "" }, "vm.openvmm"},
		{"relative openvmm", func(c *Config) { c.VM.OpenVMM = "openvmm.exe" }, "vm.openvmm"},
		{"libkrun", func(c *Config) { c.VM.Libkrun = c.InitPath }, "libkrun helper"},
		{"libkrunfw", func(c *Config) { c.VM.Libkrunfw = c.InitPath }, "libkrun helper"},
		{"seccomp log", func(c *Config) { c.VM.SeccompLog = true }, "seccomp"},
		{"runsc", func(c *Config) { c.Runsc.Platform = "systrap" }, "gVisor helper"},
		{"lower dir", func(c *Config) { c.LowerDirs = []string{c.DataDir} }, "gVisor helper"},
		{"mounts", func(c *Config) { c.Mounts = sample(dir).Mounts }, "vm.shares"},
		{"small mtu", func(c *Config) { c.MTU = 500 }, "MTU"},
		{"large mtu", func(c *Config) { c.MTU = 9000 }, "MTU"},
		{"long host name", func(c *Config) { c.Hostname = strings.Repeat("a", 64) }, "host name"},
		{"no init", func(c *Config) { c.InitPath = "" }, "init_path"},
		{"agent", func(c *Config) { c.AgentGID = -1 }, "agent"},
		{"cpus", func(c *Config) { c.VM.CPUs = 0 }, "CPUs"},
		{"share comma", func(c *Config) { c.VM.Shares[0].Path = filepath.Join(dir, "a,b") }, "comma"},
		{"disk comma", func(c *Config) { c.VM.Disks[0].Path = filepath.Join(dir, "a,b.img") }, "comma"},
		{"disk semicolon", func(c *Config) { c.VM.Disks[1].Path = filepath.Join(dir, "a;direct") }, "semicolon"},
		{"boot comma", func(c *Config) { c.VM.BootDir = filepath.Join(dir, "guest,files") }, "comma"},
		{"runtime comma", func(c *Config) { c.RuntimeDir = filepath.Join(dir, "r,un") }, "comma"},
		{"runtime equals sign", func(c *Config) { c.RuntimeDir = filepath.Join(dir, "r=un") }, "equals sign"},
		{"long socket", func(c *Config) {
			c.RuntimeDir = filepath.Join(dir, strings.Repeat("r", OpenVMMMaxSocketPath-len(dir)-len("/guest/vsock.sock")))
		}, "too long for a Unix socket on Windows"},
		{"bad MAC", func(c *Config) { c.VM.MAC = "5A:94:EF:E4:0C:DE" }, "MAC"},
	}
	for _, tt := range tests {
		c := sampleOpenVMM(dir)
		tt.change(c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
	good := []func(*Config){
		func(*Config) {},
		// A builder VM has no host name, no network card and one disk.
		func(c *Config) { c.Hostname, c.VM.MAC, c.VM.Shares, c.VM.Disks = "", "", nil, c.VM.Disks[1:] },
		func(c *Config) { c.MTU = 1500 },
		func(c *Config) { c.MTU = 576 },
		// The kernel and openvmm.exe are separate arguments, so a comma
		// in their paths is not a problem.
		func(c *Config) { c.VM.Kernel = filepath.Join(dir, "a,b", "vmlinux") },
	}
	for i, change := range good {
		c := sampleOpenVMM(dir)
		change(c)
		if err := c.Validate(); err != nil {
			t.Errorf("good config %d: %v", i, err)
		}
	}
	// The other kinds refuse vm.openvmm. The paths of the samples are
	// absolute on each system, so that only vm.openvmm is wrong.
	krun, vz := sampleKrun(dir), sampleVZ(dir)
	krun.VM.Libkrun, krun.VM.Libkrunfw = filepath.Join(dir, "libkrun.so.1"), filepath.Join(dir, "libkrunfw.so.5")
	vz.VM.Kernel = filepath.Join(dir, "Image")
	for _, c := range []*Config{krun, vz} {
		c.InitPath = filepath.Join(dir, "sandpit-init")
		c.VM.Shares[0].Path = filepath.Join(dir, "app")
		c.VM.OpenVMM = filepath.Join(dir, "openvmm.exe")
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "vm.openvmm") {
			t.Errorf("%s with vm.openvmm: %v", c.Kind, err)
		}
	}
}

func TestOpenVMMProbeResultOK(t *testing.T) {
	if !(OpenVMMProbeResult{Version: "openvmm 0.5.0"}).OK() {
		t.Error("a good result is not OK")
	}
	for _, r := range []OpenVMMProbeResult{{WHP: "x"}, {OpenVMM: "x"}, {Boot: "x"}, {Jail: "x"}} {
		if r.OK() {
			t.Errorf("%+v is OK", r)
		}
	}
}
