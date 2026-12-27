package vmmconf

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// Kinds of helper (Config.Kind).
const (
	// KindGVisor is the gVisor helper, "sandpit-vmm gvisor".
	KindGVisor = "gvisor"
	// KindLibkrun is the libkrun helper on Linux, "sandpit-vmm krun". One
	// helper process holds the VMM of one microVM, the user-space network
	// stack and helper.sock.
	KindLibkrun = "libkrun"
	// KindVZ is the Virtualization.framework helper on macOS, "sandpit-vmm
	// vz". One helper process holds one microVM, the user-space network
	// stack and helper.sock. The VMM itself runs in a process of
	// Virtualization.framework.
	KindVZ = "vz"
	// KindOpenVMM is the OpenVMM helper on Windows, "sandpit-vmm
	// openvmm". One helper process holds the user-space network stack and
	// helper.sock. The VMM of the microVM runs in a child process of the
	// helper, openvmm.exe.
	KindOpenVMM = "openvmm"
)

// OpenVMMMaxSocketPath is the longest path of a Unix socket on Windows, in
// bytes (UNIX_PATH_MAX is 108 with the terminating zero byte). The OpenVMM
// helper refuses a longer path of the console socket or of the hybrid vsock
// socket.
const OpenVMMMaxSocketPath = 107

// VM is the microVM section of vmm.json for a KindLibkrun, KindVZ or
// KindOpenVMM helper. The helper makes the network card and the console
// itself, so the section has no file descriptors. Config.VMSpec adds them,
// and it adds the agent socket in the runtime folder.
//
// The section has no secrets.
type VM struct {
	// Libkrun and Libkrunfw are the absolute paths of libkrun.so.1 and of
	// libkrunfw.so.5, which holds the guest kernel. The helper loads them
	// by these paths before its jail. A KindVZ or KindOpenVMM file must
	// not have them.
	Libkrun   string `json:"libkrun"`
	Libkrunfw string `json:"libkrunfw"`
	// Kernel is the uncompressed guest kernel image of the macOS helper
	// (Image) and of the Windows helper (vmlinux on x64, Image on Arm64).
	// A KindVZ or KindOpenVMM file must have it. libkrun takes the kernel
	// from libkrunfw, so a KindLibkrun file must not have it.
	Kernel string `json:"kernel,omitempty"`
	// OpenVMM is the absolute path of openvmm.exe, which the Windows
	// helper starts as its child process. A KindOpenVMM file must have it,
	// and the other kinds must not.
	OpenVMM string `json:"openvmm,omitempty"`
	// CPUs is the number of virtual CPUs (1 to vmspec.MaxCPUs).
	CPUs int `json:"cpus"`
	// MemoryMiB is the guest memory in MiB (vmspec.MinMemoryMiB to
	// vmspec.MaxMemoryMiB).
	MemoryMiB int `json:"memory_mib"`
	// BootDir is the boot share: the host folder that the guest sees as
	// its root file system at boot, for example the guest-files folder of
	// the sandbox. The VMM always shows it read-only.
	BootDir string `json:"boot_dir"`
	// Disks are the raw disk images: the read-only base disk, the
	// read-only layers disk (optional) and the read-write disk of a
	// sandbox, or the disks of a builder VM.
	Disks []vmspec.Disk `json:"disks,omitempty"`
	// Shares are the host folders that the guest mounts with virtio-fs.
	Shares []vmspec.Share `json:"shares,omitempty"`
	// VsockPort is the guest vsock port of the guest agent. 0 means
	// guestproto.VsockPort.
	VsockPort uint32 `json:"vsock_port,omitempty"`
	// MAC is the link address of the guest network card. Empty means no
	// network card, as in the builder VM. The VM then has no network. In
	// an OpenVMM microVM, the guest makes the network device itself, and
	// its frames go over vsock (see vmspec.Net.Stream).
	MAC string `json:"mac,omitempty"`
	// SeccompLog changes the seccomp filter of the helper for the
	// development of the filter: the filter allows each native system
	// call that it would refuse, and the kernel logs the call
	// (SECCOMP_RET_LOG). The other parts of the jail do not change. Use it
	// only to find the system calls of a new libkrun version.
	SeccompLog bool `json:"seccomp_log,omitempty"`
}

// AgentSocketPath returns the path of the guest agent socket in the
// runtime folder. In the libkrun helper, libkrun makes this socket and
// sends each connection to the guest agent over vsock. The vz and openvmm
// helpers make the socket themselves, and connect each connection to the
// vsock device of the VM. The gVisor helper uses the same path.
func (c *Config) AgentSocketPath() string {
	return filepath.Join(c.RuntimeDir, GuestDir, AgentSocket)
}

// VMSpec returns the VM description of a KindLibkrun, KindVZ or
// KindOpenVMM configuration for the VMM binding. netFD is the end of the
// SOCK_DGRAM socket pair that the VMM gets. It is not used when the VM has
// no network card, or when the network card is a vsock stream (always for
// KindOpenVMM). consoleFD is the write end of the console pipe, or 0 for no
// console. The agent socket is AgentSocketPath.
func (c *Config) VMSpec(netFD, consoleFD int) (*vmspec.VM, error) {
	v := c.VM
	if v == nil {
		return nil, errors.New("vmm.json has no vm section")
	}
	port := v.VsockPort
	if port == 0 {
		port = guestproto.VsockPort
	}
	vm := &vmspec.VM{
		CPUs:      v.CPUs,
		MemoryMiB: v.MemoryMiB,
		BootDir:   v.BootDir,
		InitPath:  c.InitPath,
		Disks:     slices.Clone(v.Disks),
		Shares:    slices.Clone(v.Shares),
		Agent:     vmspec.Agent{Port: port, Socket: c.AgentSocketPath()},
		Console:   vmspec.Console{FD: consoleFD},
		Libkrun:   v.Libkrun,
		Libkrunfw: v.Libkrunfw,
		Kernel:    v.Kernel,
	}
	switch {
	case v.MAC != "" && c.Kind == KindOpenVMM:
		vm.Net = &vmspec.Net{Stream: true, MAC: v.MAC}
	case v.MAC != "":
		vm.Net = &vmspec.Net{FD: netFD, MAC: v.MAC}
	}
	if err := vm.Validate(); err != nil {
		return nil, fmt.Errorf("vm: %w", err)
	}
	return vm, nil
}

// validateLibkrun checks the configuration of a libkrun helper.
func (c *Config) validateLibkrun() error {
	v := c.VM
	if v == nil {
		return errors.New("a libkrun helper needs a vm section")
	}
	// The host name goes to the guest in the boot share. The helper does
	// not use it, so it can be empty, for example for a builder VM.
	if len(c.Hostname) > 63 {
		return fmt.Errorf("bad host name %q", c.Hostname)
	}
	for _, p := range []struct{ what, path string }{
		{"runtime_dir", c.RuntimeDir}, {"data_dir", c.DataDir}, {"init_path", c.InitPath},
		{"vm.libkrun", v.Libkrun}, {"vm.libkrunfw", v.Libkrunfw},
	} {
		if err := absClean(p.what, p.path); err != nil {
			return err
		}
	}
	if len(c.LowerDirs) > 0 || c.Runsc.Path != "" || c.Runsc.Platform != "" || len(c.Runsc.ExtraFlags) > 0 || c.NoCgroups {
		return errors.New("lower_dirs, runsc and no_cgroups are settings of the gVisor helper; a libkrun helper must not have them")
	}
	if len(c.Mounts) > 0 || len(c.Shadows) > 0 {
		return errors.New("a libkrun helper takes its host folders from vm.shares; mounts and shadows must be empty")
	}
	if v.Kernel != "" {
		return errors.New("vm.kernel is for the macOS helper; libkrun takes the guest kernel from libkrunfw, so leave vm.kernel empty")
	}
	if v.OpenVMM != "" {
		return errors.New("vm.openvmm is for the Windows helper; a libkrun helper must not have it")
	}
	if c.MTU != 0 && (c.MTU < 576 || c.MTU > 65535) {
		return fmt.Errorf("bad MTU %d", c.MTU)
	}
	if c.AgentUID < 0 || c.AgentGID < 0 {
		return errors.New("negative agent ID")
	}
	// Two different descriptors, so that the check of the description
	// passes; the helper gives the real ones.
	_, err := c.VMSpec(vmspec.MinFD, vmspec.MinFD+1)
	return err
}

// validateVZ checks the configuration of a vz helper.
func (c *Config) validateVZ() error {
	v := c.VM
	if v == nil {
		return errors.New("a vz helper needs a vm section")
	}
	if len(c.Hostname) > 63 {
		return fmt.Errorf("bad host name %q", c.Hostname)
	}
	for _, p := range []struct{ what, path string }{
		{"runtime_dir", c.RuntimeDir}, {"data_dir", c.DataDir}, {"init_path", c.InitPath},
		{"vm.kernel", v.Kernel},
	} {
		if err := absClean(p.what, p.path); err != nil {
			return err
		}
	}
	if len(c.LowerDirs) > 0 || c.Runsc.Path != "" || c.Runsc.Platform != "" || len(c.Runsc.ExtraFlags) > 0 || c.NoCgroups {
		return errors.New("lower_dirs, runsc and no_cgroups are settings of the gVisor helper; a vz helper must not have them")
	}
	if len(c.Mounts) > 0 || len(c.Shadows) > 0 {
		return errors.New("a vz helper takes its host folders from vm.shares; mounts and shadows must be empty")
	}
	if v.Libkrun != "" || v.Libkrunfw != "" {
		return errors.New("vm.libkrun and vm.libkrunfw are for the libkrun helper; a vz helper boots vm.kernel")
	}
	if v.OpenVMM != "" {
		return errors.New("vm.openvmm is for the Windows helper; a vz helper must not have it")
	}
	if v.SeccompLog {
		return errors.New("vm.seccomp_log is for the libkrun helper; macOS has no seccomp")
	}
	if c.MTU != 0 && (c.MTU < 1500 || c.MTU > 65535) {
		return fmt.Errorf("bad MTU %d; Virtualization.framework takes 1500 to 65535", c.MTU)
	}
	if c.AgentUID < 0 || c.AgentGID < 0 {
		return errors.New("negative agent ID")
	}
	_, err := c.VMSpec(vmspec.MinFD, vmspec.MinFD+1)
	return err
}

// validateOpenVMM checks the configuration of an openvmm helper.
func (c *Config) validateOpenVMM() error {
	v := c.VM
	if v == nil {
		return errors.New("an openvmm helper needs a vm section")
	}
	if len(c.Hostname) > 63 {
		return fmt.Errorf("bad host name %q", c.Hostname)
	}
	for _, p := range []struct{ what, path string }{
		{"runtime_dir", c.RuntimeDir}, {"data_dir", c.DataDir}, {"init_path", c.InitPath},
		{"vm.kernel", v.Kernel}, {"vm.openvmm", v.OpenVMM},
	} {
		if err := absClean(p.what, p.path); err != nil {
			return err
		}
	}
	if len(c.LowerDirs) > 0 || c.Runsc.Path != "" || c.Runsc.Platform != "" || len(c.Runsc.ExtraFlags) > 0 || c.NoCgroups {
		return errors.New("lower_dirs, runsc and no_cgroups are settings of the gVisor helper; an openvmm helper must not have them")
	}
	if len(c.Mounts) > 0 || len(c.Shadows) > 0 {
		return errors.New("an openvmm helper takes its host folders from vm.shares; mounts and shadows must be empty")
	}
	if v.Libkrun != "" || v.Libkrunfw != "" {
		return errors.New("vm.libkrun and vm.libkrunfw are for the libkrun helper; an openvmm helper boots vm.kernel")
	}
	if v.SeccompLog {
		return errors.New("vm.seccomp_log is for the libkrun helper; Windows has no seccomp")
	}
	// The frames of the guest go over vsock with a 2-byte length, and the
	// stream link of the network stack takes at most netconf.MTU.
	if c.MTU != 0 && (c.MTU < 576 || c.MTU > netconf.MTU) {
		return fmt.Errorf("bad MTU %d; the network over vsock takes 576 to %d", c.MTU, netconf.MTU)
	}
	if c.AgentUID < 0 || c.AgentGID < 0 {
		return errors.New("negative agent ID")
	}
	if err := c.checkOpenVMMPaths(); err != nil {
		return err
	}
	_, err := c.VMSpec(0, 0)
	return err
}

// checkOpenVMMPaths checks the paths that go into option values of
// openvmm.exe. OpenVMM splits the values of --virtio-fs, --virtio-blk and
// --virtio-console at each comma, so these paths must not have a comma.
// The value of --virtio-blk also has options after a semicolon, and the
// value of --virtio-console is split again at each equals sign. The
// sockets that openvmm.exe makes must fit a Unix socket address on
// Windows.
func (c *Config) checkOpenVMMPaths() error {
	v := c.VM
	check := func(what, p, bad string) error {
		if strings.ContainsAny(p, bad) {
			return fmt.Errorf("%s %q has a comma or a semicolon; OpenVMM cannot use this path", what, p)
		}
		return nil
	}
	if err := check("vm.boot_dir", v.BootDir, ","); err != nil {
		return err
	}
	for i, s := range v.Shares {
		if err := check(fmt.Sprintf("vm.shares[%d].path", i), s.Path, ","); err != nil {
			return err
		}
	}
	for i, d := range v.Disks {
		if err := check(fmt.Sprintf("vm.disks[%d].path", i), d.Path, ",;"); err != nil {
			return err
		}
	}
	for _, name := range []string{ConsoleSocket, VsockSocket} {
		p := filepath.Join(c.RuntimeDir, GuestDir, name)
		if err := check("the socket", p, ","); err != nil {
			return err
		}
		if len(p) > OpenVMMMaxSocketPath {
			return fmt.Errorf("the socket path %q has more than %d bytes, which is too long for a Unix socket on Windows; use a shorter runtime folder", p, OpenVMMMaxSocketPath)
		}
	}
	// The value "listen=<path>" of --virtio-console ends at the next
	// equals sign.
	if p := filepath.Join(c.RuntimeDir, GuestDir, ConsoleSocket); strings.Contains(p, "=") {
		return fmt.Errorf("the socket %q has an equals sign; OpenVMM cannot use this path", p)
	}
	return nil
}

// OpenVMMProbeResult is the output of "sandpit-vmm openvmm --probe", one
// JSON object. WHP, OpenVMM, Boot and Jail are error texts, or empty when
// the check passed.
type OpenVMMProbeResult struct {
	// WHP is the result of the check of the Windows Hypervisor Platform:
	// WinHvPlatform.dll loads, and the hypervisor runs.
	WHP string `json:"whp,omitempty"`
	// OpenVMM is the result of the check of openvmm.exe: the file is
	// there, and it answers --version.
	OpenVMM string `json:"openvmm,omitempty"`
	// Version is the version line of openvmm.exe (cleaned and cut), when
	// the check of openvmm.exe passed.
	Version string `json:"version,omitempty"`
	// Boot is the result of a test boot of the guest kernel in openvmm.exe
	// with a read-only virtio-fs root share, a virtio console and a
	// hybrid vsock device. The probe starts openvmm.exe in the jail of the
	// probe, so the check also shows that the Windows Hypervisor Platform
	// works in the jail.
	Boot string `json:"boot,omitempty"`
	// Jail is the result of the check of the jail of the probe: a
	// restricted or AppContainer token, and a job object.
	Jail string `json:"jail,omitempty"`
}

// OK tells if all checks passed.
func (r OpenVMMProbeResult) OK() bool {
	return r.WHP == "" && r.OpenVMM == "" && r.Boot == "" && r.Jail == ""
}

// VZProbeResult is the output of "sandpit-vmm vz --probe", one JSON
// object. VZ, Config and Seatbelt are error texts, or empty when the check
// passed.
type VZProbeResult struct {
	// MacOS is the version of macOS, for example "15.1".
	MacOS string `json:"macos,omitempty"`
	// VZ is the result of the check of Virtualization.framework: the
	// host supports virtual machines, and sandpit-vmm has the
	// com.apple.security.virtualization entitlement.
	VZ string `json:"vz,omitempty"`
	// Config is the result of the validation of a test VM with the guest
	// kernel. The probe does not start the VM.
	Config string `json:"config,omitempty"`
	// Seatbelt is the result of the Seatbelt profile of the helper. The
	// probe applies the profile to itself as its last check, so that
	// macOS compiles the profile.
	Seatbelt string `json:"seatbelt,omitempty"`
}

// OK tells if all checks passed.
func (r VZProbeResult) OK() bool { return r.VZ == "" && r.Config == "" && r.Seatbelt == "" }

// KrunProbeResult is the output of "sandpit-vmm probe --krun", one JSON
// object. KVM, Network, Libkrun, Config and Jail are error texts, or empty
// when the check passed.
type KrunProbeResult struct {
	// KVM is the result of the check of /dev/kvm: the device opens for
	// reading and writing, and it has the KVM API version 12.
	KVM string `json:"kvm,omitempty"`
	// Network is the result of the check of the network namespace: it has
	// no network that a helper could use.
	Network string `json:"network,omitempty"`
	// Libkrun is the result of the load of libkrunfw and libkrun.
	Libkrun string `json:"libkrun,omitempty"`
	// Config is the result of a test configuration of a small VM with
	// libkrun. The probe does not start the VM.
	Config string `json:"config,omitempty"`
	// Jail is the result of the jail of the libkrun helper.
	Jail string `json:"jail,omitempty"`
	// LandlockABI is the Landlock ABI version of the kernel, 0 when the
	// kernel has no Landlock.
	LandlockABI int `json:"landlock_abi"`
}

// OK tells if all checks passed.
func (r KrunProbeResult) OK() bool {
	return r.KVM == "" && r.Network == "" && r.Libkrun == "" && r.Config == "" && r.Jail == ""
}
