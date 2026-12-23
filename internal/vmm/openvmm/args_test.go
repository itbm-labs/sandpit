package openvmm

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// abs returns the absolute form of the slash path p on this system: on
// Windows, the path on drive C.
func abs(p string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(p)
	}
	return p
}

// goldenConfig returns the configuration of a sandbox with a base disk, a
// read-write disk, a workspace share and a read-only share.
func goldenConfig() *vmmconf.Config {
	data := abs("/sp/data/sandboxes/0123456789ab")
	return &vmmconf.Config{
		Version:    vmmconf.Version,
		Kind:       vmmconf.KindOpenVMM,
		SandboxID:  "0123456789ab",
		Hostname:   "box",
		RuntimeDir: abs("/sp/run/sb/0123456789ab"),
		DataDir:    data,
		InitPath:   abs("/sp/lib/sandpit-init"),
		AgentUID:   1000,
		AgentGID:   1000,
		VM: &vmmconf.VM{
			OpenVMM:   abs("/sp/lib/openvmm.exe"),
			Kernel:    abs("/sp/lib/guest/amd64/vmlinux"),
			CPUs:      4,
			MemoryMiB: 4096,
			BootDir:   filepath.Join(data, vmmconf.GuestFilesDir),
			Disks: []vmspec.Disk{
				{ID: guestproto.DiskSerialBase, Path: abs("/sp/data/templates/disks/abc.img"), ReadOnly: true},
				{ID: guestproto.DiskSerialRW, Path: filepath.Join(data, "disk.img")},
			},
			Shares: []vmspec.Share{
				{Tag: "m0", Path: abs("/src/app")},
				{Tag: "m1", Path: abs("/src/ref"), ReadOnly: true},
			},
			MAC: "5a:94:ef:e4:0c:de",
		},
	}
}

func TestArgsGolden(t *testing.T) {
	cfg := goldenConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	rt := newRuntime(cfg)
	rt.Arch = "amd64"
	got, err := Args(cfg, rt)
	if err != nil {
		t.Fatal(err)
	}
	guest := filepath.Join(cfg.RuntimeDir, "guest")
	want := []string{
		"--single-process",
		"--hypervisor", "whp",
		"-p", "4",
		"-m", "4096M",
		"--kernel", abs("/sp/lib/guest/amd64/vmlinux"),
		"--cmdline", "console=hvc0 root=sandpit-boot rootfstype=virtiofs ro init=/bin/sandpit-init panic=-1 panic_print=0 nomodule quiet",
		"--com1", "none",
		"--virtio-console", "listen=" + filepath.Join(guest, "console.sock"),
		"--virtio-fs-bus", "pci",
		"--virtio-fs", "sandpit-boot," + filepath.Join(cfg.DataDir, "guest-files") + ",ro",
		"--virtio-fs", "m0," + abs("/src/app") + ",uid=1000,gid=1000,metadata",
		"--virtio-fs", "m1," + abs("/src/ref") + ",uid=1000,gid=1000,metadata,ro",
		"--virtio-blk", "file:" + abs("/sp/data/templates/disks/abc.img") + ",ro,serial=sandpit-base",
		"--virtio-blk", "file:" + filepath.Join(cfg.DataDir, "disk.img") + ",serial=sandpit-rw",
		"--virtio-vsock-bus", "pci",
		"--virtio-vsock-path", filepath.Join(guest, "vsock.sock"),
		"--virtio-rng",
		"--guest-shutdown-action", "exit",
		"--guest-reset-action", "exit:3",
		"--guest-crash-action", "exit:4",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Args:\n got %q\nwant %q", got, want)
	}
	checkNoNetwork(t, got)

	// Arm64 boots with a device tree.
	rt.Arch = "arm64"
	got, err = Args(cfg, rt)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, append(slices.Clone(want), "--device-tree")) {
		t.Errorf("Args on arm64:\n got %q", got)
	}
	checkNoNetwork(t, got)

	// A builder VM: no network card, no shares, one disk. The agent IDs
	// are not set, so the shares would get 1000.
	cfg.VM.MAC, cfg.VM.Shares, cfg.VM.Disks = "", nil, cfg.VM.Disks[1:]
	cfg.AgentUID, cfg.AgentGID = 0, 0
	got, err = Args(cfg, newRuntime(cfg))
	if err != nil {
		t.Fatal(err)
	}
	checkNoNetwork(t, got)
	if n := countFlag(got, "--virtio-blk"); n != 1 || countFlag(got, "--virtio-fs") != 1 {
		t.Errorf("builder VM: %d disks, %d shares: %q", n, countFlag(got, "--virtio-fs"), got)
	}
	cfg = goldenConfig()
	cfg.AgentUID, cfg.AgentGID = 0, 0
	got, _ = Args(cfg, newRuntime(cfg))
	if !slices.Contains(got, "m0,"+abs("/src/app")+",uid=1000,gid=1000,metadata") {
		t.Errorf("default agent IDs: %q", got)
	}
	cfg.AgentUID, cfg.AgentGID = 1001, 1002
	got, _ = Args(cfg, newRuntime(cfg))
	if !slices.Contains(got, "m0,"+abs("/src/app")+",uid=1001,gid=1002,metadata") {
		t.Errorf("agent IDs 1001 and 1002: %q", got)
	}
}

// checkNoNetwork makes sure that args give openvmm.exe no network path
// that does not go through the gateway, no management socket, no display
// and no Hyper-V enlightenments.
func checkNoNetwork(t *testing.T, args []string) {
	t.Helper()
	for _, a := range args {
		for _, bad := range []string{"--net", "--virtio-net", "--nic", "--rpc", "--gfx", "--vnc", "--hv", "--vmbus-vsock-path"} {
			if a == bad || strings.HasPrefix(a, bad+"=") {
				t.Errorf("the arguments have %q", a)
			}
		}
		if strings.Contains(a, "consomme") {
			t.Errorf("the arguments have consomme: %q", a)
		}
	}
	if countFlag(args, "--virtio-vsock-path") != 1 {
		t.Errorf("the arguments have no single --virtio-vsock-path: %q", args)
	}
}

func countFlag(args []string, flag string) int {
	n := 0
	for _, a := range args {
		if a == flag {
			n++
		}
	}
	return n
}

func TestArgsErrors(t *testing.T) {
	long := abs("/" + strings.Repeat("r", vmmconf.OpenVMMMaxSocketPath))
	tests := []struct {
		name string
		edit func(*vmmconf.Config, *Runtime)
		want string
	}{
		{"kind", func(c *vmmconf.Config, _ *Runtime) { c.Kind = vmmconf.KindVZ }, "not for an openvmm helper"},
		{"no vm", func(c *vmmconf.Config, _ *Runtime) { c.VM = nil }, "no vm section"},
		{"no kernel", func(c *vmmconf.Config, _ *Runtime) { c.VM.Kernel = "" }, "no guest kernel"},
		{"arch", func(_ *vmmconf.Config, rt *Runtime) { rt.Arch = "riscv64" }, "amd64 and arm64"},
		{"no command line", func(_ *vmmconf.Config, rt *Runtime) { rt.CommandLine = "" }, "command line"},
		{"newline in command line", func(_ *vmmconf.Config, rt *Runtime) { rt.CommandLine = "a\nb" }, "command line"},
		{"share comma", func(c *vmmconf.Config, _ *Runtime) { c.VM.Shares[1].Path = abs("/src/a,ro") }, "comma"},
		{"disk comma", func(c *vmmconf.Config, _ *Runtime) { c.VM.Disks[1].Path = abs("/d/a,ro.img") }, "comma"},
		{"disk semicolon", func(c *vmmconf.Config, _ *Runtime) { c.VM.Disks[1].Path = abs("/d/a;direct") }, "semicolon"},
		{"boot comma", func(c *vmmconf.Config, _ *Runtime) { c.VM.BootDir = abs("/d/boot,rw") }, "comma"},
		{"boot tag", func(c *vmmconf.Config, _ *Runtime) { c.VM.Shares[0].Tag = bootTag }, "boot share"},
		{"long console socket", func(_ *vmmconf.Config, rt *Runtime) { rt.ConsoleSocket = long }, "too long"},
		{"long vsock socket", func(_ *vmmconf.Config, rt *Runtime) { rt.VsockSocket = long }, "too long"},
		{"relative vsock socket", func(_ *vmmconf.Config, rt *Runtime) { rt.VsockSocket = "vsock.sock" }, "not absolute"},
		{"console socket comma", func(_ *vmmconf.Config, rt *Runtime) { rt.ConsoleSocket = abs("/r,un/console.sock") }, "comma"},
		{"console socket equals sign", func(_ *vmmconf.Config, rt *Runtime) { rt.ConsoleSocket = abs("/r=un/console.sock") }, "equals sign"},
		{"bad CPUs", func(c *vmmconf.Config, _ *Runtime) { c.VM.CPUs = 0 }, "CPUs"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := goldenConfig()
			rt := newRuntime(cfg)
			rt.Arch = "amd64"
			tt.edit(cfg, &rt)
			args, err := Args(cfg, rt)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Args() = %q, %v; want an error with %q", args, err, tt.want)
			}
		})
	}
	// A socket path of exactly the limit works.
	cfg := goldenConfig()
	rt := newRuntime(cfg)
	rt.Arch = "amd64"
	rt.VsockSocket = long[:vmmconf.OpenVMMMaxSocketPath]
	if _, err := Args(cfg, rt); err != nil {
		t.Errorf("a socket path of %d bytes: %v", vmmconf.OpenVMMMaxSocketPath, err)
	}
	// OpenVMM does not split the value of --virtio-vsock-path, so an
	// equals sign is not a problem there.
	rt = newRuntime(cfg)
	rt.Arch = "amd64"
	rt.VsockSocket = abs("/r=un/vsock.sock")
	if _, err := Args(cfg, rt); err != nil {
		t.Errorf("a vsock socket path with an equals sign: %v", err)
	}
}

func TestCommandLine(t *testing.T) {
	want := "console=hvc0 root=sandpit-boot rootfstype=virtiofs ro init=/bin/sandpit-init panic=-1 panic_print=0 nomodule quiet"
	if got := commandLine(); got != want {
		t.Errorf("commandLine() = %q, want %q", got, want)
	}
	if got := probeCommandLine(); strings.Contains(got, "quiet") || !strings.HasPrefix(got, "console=hvc0 root=sandpit-boot ") {
		t.Errorf("probeCommandLine() = %q", got)
	}
}

func TestChildEnv(t *testing.T) {
	env := childEnv(func(string) string { return "" })
	if !slices.Equal(env, []string{"OPENVMM_LOG=warn"}) {
		t.Errorf("childEnv with no SystemRoot = %q", env)
	}
	env = childEnv(func(k string) string {
		if k == "SystemRoot" {
			return `C:\Windows`
		}
		return "secret"
	})
	if !slices.Equal(env, []string{"OPENVMM_LOG=warn", `SystemRoot=C:\Windows`}) {
		t.Errorf("childEnv = %q", env)
	}
}
