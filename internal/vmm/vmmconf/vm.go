package vmmconf

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/itbm/sandpit/internal/guestproto"
	"github.com/itbm/sandpit/internal/vmm/vmspec"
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
)

// VM is the microVM section of vmm.json for a KindLibkrun or a KindVZ
// helper. The helper makes the network card and the console itself, so
// the section has no file descriptors. Config.VMSpec adds them, and it
// adds the agent socket in the runtime folder.
//
// The section has no secrets.
type VM struct {
	// Libkrun and Libkrunfw are the absolute paths of libkrun.so.1 and of
	// libkrunfw.so.5, which holds the guest kernel. The helper loads them
	// by these paths before its jail. A KindVZ file must not have them.
	Libkrun   string `json:"libkrun"`
	Libkrunfw string `json:"libkrunfw"`
	// Kernel is the uncompressed guest kernel image (Image) of the macOS
	// helper. A KindVZ file must have it. libkrun takes the kernel from
	// libkrunfw, so a KindLibkrun file must not have it.
	Kernel string `json:"kernel,omitempty"`
	// CPUs is the number of virtual CPUs (1 to vmspec.MaxCPUs).
	CPUs int `json:"cpus"`
	// MemoryMiB is the guest memory in MiB (vmspec.MinMemoryMiB to
	// vmspec.MaxMemoryMiB).
	MemoryMiB int `json:"memory_mib"`
	// BootDir is the boot share: the host folder that the guest sees as
	// its root file system at boot, for example the guest-files folder of
	// the sandbox. The VMM always shows it read-only.
	BootDir string `json:"boot_dir"`
	// Disks are the raw disk images: the read-only base disk and the
	// read-write disk of a sandbox, or the one disk of a builder VM.
	Disks []vmspec.Disk `json:"disks,omitempty"`
	// Shares are the host folders that the guest mounts with virtio-fs.
	Shares []vmspec.Share `json:"shares,omitempty"`
	// VsockPort is the guest vsock port of the guest agent. 0 means
	// guestproto.VsockPort.
	VsockPort uint32 `json:"vsock_port,omitempty"`
	// MAC is the link address of the guest network card. Empty means no
	// network card, as in the builder VM. The VM then has no network.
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
// sends each connection to the guest agent over vsock. The vz helper makes
// the socket itself, and connects each connection to the vsock device of
// the VM. The gVisor helper uses the same path.
func (c *Config) AgentSocketPath() string {
	return filepath.Join(c.RuntimeDir, GuestDir, AgentSocket)
}

// VMSpec returns the VM description of a KindLibkrun or KindVZ
// configuration for the VMM binding. netFD is the end of the SOCK_DGRAM socket pair that the
// VMM gets. It is not used when the VM has no network card. consoleFD is
// the write end of the console pipe, or 0 for no console. The agent socket
// is AgentSocketPath.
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
	if v.MAC != "" {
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
	if c.LowerDir != "" || c.Runsc.Path != "" || c.Runsc.Platform != "" || len(c.Runsc.ExtraFlags) > 0 || c.NoCgroups {
		return errors.New("lower_dir, runsc and no_cgroups are settings of the gVisor helper; a libkrun helper must not have them")
	}
	if len(c.Mounts) > 0 || len(c.Shadows) > 0 {
		return errors.New("a libkrun helper takes its host folders from vm.shares; mounts and shadows must be empty")
	}
	if v.Kernel != "" {
		return errors.New("vm.kernel is for the macOS helper; libkrun takes the guest kernel from libkrunfw, so leave vm.kernel empty")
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
	if c.LowerDir != "" || c.Runsc.Path != "" || c.Runsc.Platform != "" || len(c.Runsc.ExtraFlags) > 0 || c.NoCgroups {
		return errors.New("lower_dir, runsc and no_cgroups are settings of the gVisor helper; a vz helper must not have them")
	}
	if len(c.Mounts) > 0 || len(c.Shadows) > 0 {
		return errors.New("a vz helper takes its host folders from vm.shares; mounts and shadows must be empty")
	}
	if v.Libkrun != "" || v.Libkrunfw != "" {
		return errors.New("vm.libkrun and vm.libkrunfw are for the libkrun helper; a vz helper boots vm.kernel")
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
// object. KVM, Libkrun, Config and Jail are error texts, or empty when the
// check passed.
type KrunProbeResult struct {
	// KVM is the result of the check of /dev/kvm: the device opens for
	// reading and writing, and it has the KVM API version 12.
	KVM string `json:"kvm,omitempty"`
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
	return r.KVM == "" && r.Libkrun == "" && r.Config == "" && r.Jail == ""
}
