package openvmm

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// bootTag is the virtio-fs tag of the boot share. The guest kernel mounts
// it as the root file system (see commandLine).
const bootTag = "sandpit-boot"

// Exit codes of openvmm.exe that the command line of Args selects.
const (
	// exitPowerOff is the exit code when the guest powers off
	// (--guest-shutdown-action exit).
	exitPowerOff = 0
	// exitReset is the exit code when the guest resets, for example after
	// a kernel panic with panic=-1 (--guest-reset-action exit:3).
	exitReset = 3
	// exitCrash is the exit code when the guest crashes, for example
	// after a triple fault (--guest-crash-action exit:4).
	exitCrash = 4
)

// Runtime is the part of the command line of openvmm.exe that is not in
// vmm.json.
type Runtime struct {
	// Arch is the CPU architecture of the host and of the guest: "amd64"
	// or "arm64". An Arm64 guest boots with a device tree.
	Arch string
	// CommandLine is the kernel command line.
	CommandLine string
	// ConsoleSocket is the absolute path of the Unix socket on which
	// openvmm.exe gives the guest console (hvc0).
	ConsoleSocket string
	// VsockSocket is the absolute path of the hybrid vsock socket of
	// openvmm.exe (see DialHybrid).
	VsockSocket string
}

// newRuntime returns the runtime part of the command line of the microVM
// of cfg on this host.
func newRuntime(cfg *vmmconf.Config) Runtime {
	return Runtime{
		Arch:          runtime.GOARCH,
		CommandLine:   commandLine(),
		ConsoleSocket: filepath.Join(cfg.RuntimeDir, vmmconf.GuestDir, vmmconf.ConsoleSocket),
		VsockSocket:   filepath.Join(cfg.RuntimeDir, vmmconf.GuestDir, vmmconf.VsockSocket),
	}
}

// Args returns the arguments of openvmm.exe (after the program name) for
// the microVM of cfg, which must have the kind vmmconf.KindOpenVMM:
//
//   - one process for each VM (--single-process) on WHP, with the CPUs and
//     the memory of cfg;
//   - a direct boot of the guest kernel with rt.CommandLine;
//   - no serial port, and the guest console on the Unix socket
//     rt.ConsoleSocket;
//   - the boot share (read-only) and the shares of cfg with virtio-fs. The
//     guest sees the files of a share with the agent IDs of cfg (1000 when
//     they are not set), and the "metadata" option keeps Linux modes and
//     owners in NTFS extended attributes;
//   - the disks of cfg as raw files with virtio-blk; the disk ID is the
//     serial number;
//   - a virtio-vsock device with the hybrid vsock socket rt.VsockSocket,
//     and a random number device;
//   - the exit codes exitPowerOff, exitReset and exitCrash;
//   - a device tree on Arm64.
//
// Args never gives a network card, a management socket, a display or
// Hyper-V enlightenments. The guest network goes over vsock (see the
// package documentation). Args refuses a path with a comma in a value that
// OpenVMM splits at commas, a console socket path with an equals sign, and
// a socket path that is too long for a Unix socket on Windows.
func Args(cfg *vmmconf.Config, rt Runtime) ([]string, error) {
	if cfg.Kind != vmmconf.KindOpenVMM {
		return nil, fmt.Errorf("the configuration is for a %q helper, not for an openvmm helper", cfg.Kind)
	}
	vm, err := cfg.VMSpec(0, 0)
	if err != nil {
		return nil, err
	}
	if vm.Kernel == "" {
		return nil, errors.New("the VM has no guest kernel")
	}
	if rt.Arch != "amd64" && rt.Arch != "arm64" {
		return nil, fmt.Errorf("OpenVMM boots only amd64 and arm64 guests, not %q", rt.Arch)
	}
	if rt.CommandLine == "" || strings.ContainsAny(rt.CommandLine, "\x00\n") {
		return nil, errors.New("bad kernel command line")
	}
	for _, s := range []struct{ what, path string }{{"console socket", rt.ConsoleSocket}, {"vsock socket", rt.VsockSocket}} {
		if err := checkSocket(s.what, s.path); err != nil {
			return nil, err
		}
	}
	// OpenVMM splits the value of --virtio-console at each comma, and
	// each part at each equals sign, so "listen=" takes the path only up
	// to the next equals sign.
	if strings.Contains(rt.ConsoleSocket, "=") {
		return nil, errors.New("the console socket path has an equals sign; OpenVMM cannot use this path")
	}
	if err := checkValue("boot share", vm.BootDir, ","); err != nil {
		return nil, err
	}
	uid, gid := cfg.AgentUID, cfg.AgentGID
	if uid <= 0 {
		uid = guestproto.DefaultAgentUID
	}
	if gid <= 0 {
		gid = guestproto.DefaultAgentGID
	}

	args := []string{
		"--single-process",
		"--hypervisor", "whp",
		"-p", strconv.Itoa(vm.CPUs),
		"-m", strconv.Itoa(vm.MemoryMiB) + "M",
		"--kernel", vm.Kernel,
		"--cmdline", rt.CommandLine,
		"--com1", "none",
		"--virtio-console", "listen=" + rt.ConsoleSocket,
		"--virtio-fs-bus", "pci",
		"--virtio-fs", bootTag + "," + vm.BootDir + ",ro",
	}
	for _, s := range vm.Shares {
		if s.Tag == bootTag {
			return nil, fmt.Errorf("the share tag %q is the tag of the boot share", s.Tag)
		}
		if err := checkValue("share "+s.Tag, s.Path, ","); err != nil {
			return nil, err
		}
		v := fmt.Sprintf("%s,%s,uid=%d,gid=%d,metadata", s.Tag, s.Path, uid, gid)
		if s.ReadOnly {
			v += ",ro"
		}
		args = append(args, "--virtio-fs", v)
	}
	for _, d := range vm.Disks {
		if err := checkValue("disk "+d.ID, d.Path, ",;"); err != nil {
			return nil, err
		}
		v := "file:" + d.Path
		if d.ReadOnly {
			v += ",ro"
		}
		args = append(args, "--virtio-blk", v+",serial="+d.ID)
	}
	args = append(args,
		"--virtio-vsock-bus", "pci",
		"--virtio-vsock-path", rt.VsockSocket,
		"--virtio-rng",
		"--guest-shutdown-action", "exit",
		"--guest-reset-action", "exit:"+strconv.Itoa(exitReset),
		"--guest-crash-action", "exit:"+strconv.Itoa(exitCrash),
	)
	if rt.Arch == "arm64" {
		args = append(args, "--device-tree")
	}
	return args, nil
}

// checkValue refuses a path p with one of the characters bad. OpenVMM
// splits the option value that holds the path at these characters.
func checkValue(what, p, bad string) error {
	if strings.ContainsAny(p, bad) {
		return fmt.Errorf("the path of the %s has a comma or a semicolon; OpenVMM cannot use this path", what)
	}
	return nil
}

// checkSocket checks the path of a Unix socket that openvmm.exe makes.
func checkSocket(what, p string) error {
	switch {
	case p == "" || !filepath.IsAbs(p):
		return fmt.Errorf("the %s path %q is not absolute", what, p)
	case strings.ContainsAny(p, ",\x00"):
		return fmt.Errorf("the %s path has a comma; OpenVMM cannot use this path", what)
	case len(p) > vmmconf.OpenVMMMaxSocketPath:
		return fmt.Errorf("the %s path has more than %d bytes, which is too long for a Unix socket on Windows", what, vmmconf.OpenVMMMaxSocketPath)
	}
	return nil
}

// commandLine returns the kernel command line of a VM. It is the command
// line of the macOS helper: the root file system is the read-only boot
// share, and the init is sandpit-init in it, so stage 0 of sandpit-init is
// the same as with libkrun. The console is the virtio console (hvc0).
// After a panic, the kernel restarts at once, which stops the VM (exit
// code exitReset). The command line has no secrets. OpenVMM adds its own
// values for a direct boot (for example panic=-1, debug and a console=
// value), so the guest must not depend on these.
func commandLine() string {
	return strings.Join([]string{
		"console=hvc0",
		"root=" + bootTag,
		"rootfstype=virtiofs",
		"ro",
		"init=/" + vmmconf.InitMountPoint,
		"panic=-1",
		"panic_print=0",
		"nomodule",
		"quiet",
	}, " ")
}
