package vmm

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"unsafe"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
	"kernel.org/pub/linux/libs/security/libcap/psx"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// kvmDevice is the KVM device. libkrun opens it in krun_start_enter, after
// the jail.
const kvmDevice = "/dev/kvm"

// krunJail is the jail of a libkrun helper. It lists the host files that
// the VMM still opens after the jail. The helper applies the jail after
// krun.Lib.Configure and before krun.Context.Start, so the jail has no rule
// for the init binary: Configure already mapped it.
type krunJail struct {
	// libs are libkrun and libkrunfw. They are already loaded. The rule
	// lets the dynamic loader open them again, for example when libkrun
	// loads libkrunfw by its name.
	libs []string
	// roFiles are the read-only disk images, for example the base disk.
	roFiles []string
	// rwFiles are the read-write disk images.
	rwFiles []string
	// roDirs are the folders that the guest only reads: the boot folder
	// and the read-only shares.
	roDirs []string
	// rwDirs are the read-write shares, for example the workspace.
	rwDirs []string
	// runtimeDir is the runtime folder of the sandbox. libkrun makes the
	// agent socket in it.
	runtimeDir string
	// kvm is the KVM device.
	kvm string
	// root tells that the helper runs as root on the host. The jail then
	// needs Landlock, and the helper keeps krunRootCaps.
	root bool
	// seccompLog sets the log mode of the seccomp filter (see
	// krunSeccompPolicy).
	seccompLog bool
}

// newKrunJail returns the jail of the helper of c. A helper that runs with
// user ID 0 is root on the host: the driver maps only the own user ID of
// the daemon into the user namespace of a rootless helper.
func newKrunJail(c *vmmconf.Config) krunJail {
	v := c.VM
	j := krunJail{
		libs:       []string{v.Libkrun, v.Libkrunfw},
		roDirs:     []string{v.BootDir},
		runtimeDir: c.RuntimeDir,
		kvm:        kvmDevice,
		root:       !c.Plan.Rootless || os.Geteuid() == 0,
		seccompLog: v.SeccompLog,
	}
	for _, d := range v.Disks {
		if d.ReadOnly {
			j.roFiles = append(j.roFiles, d.Path)
		} else {
			j.rwFiles = append(j.rwFiles, d.Path)
		}
	}
	for _, s := range v.Shares {
		if s.ReadOnly {
			j.roDirs = append(j.roDirs, s.Path)
		} else {
			j.rwDirs = append(j.rwDirs, s.Path)
		}
	}
	return j
}

// Landlock rights of the libkrun helper.
const (
	// krunLibRights: read and execute the libraries.
	krunLibRights landlock.AccessFSSet = llsys.AccessFSReadFile | llsys.AccessFSExecute
	// krunROFileRights: read a disk image.
	krunROFileRights landlock.AccessFSSet = llsys.AccessFSReadFile
	// krunRWFileRights: read and write a disk image. The VMM does not
	// change the size of an image.
	krunRWFileRights landlock.AccessFSSet = llsys.AccessFSReadFile | llsys.AccessFSWriteFile
	// krunRODirRights: read the files and folders of a read-only share.
	krunRODirRights landlock.AccessFSSet = llsys.AccessFSReadFile | llsys.AccessFSReadDir
	// krunShareRights are the rights in a read-write share. virtio-fs
	// makes the files, folders, links, FIFOs and sockets of the guest.
	// The guest cannot make device nodes, and it cannot execute host
	// files through the VMM. krunLandlockRules adds the refer right where
	// the kernel has it.
	krunShareRights landlock.AccessFSSet = llsys.AccessFSReadFile | llsys.AccessFSReadDir |
		llsys.AccessFSWriteFile | llsys.AccessFSTruncate | llsys.AccessFSRemoveDir |
		llsys.AccessFSRemoveFile | llsys.AccessFSMakeDir | llsys.AccessFSMakeReg |
		llsys.AccessFSMakeSym | llsys.AccessFSMakeFifo | llsys.AccessFSMakeSock
	// krunRuntimeRights are the rights in the runtime folder: files and
	// the agent socket. The helper cannot make links, folders or FIFOs
	// there, because the daemon reads the folder.
	krunRuntimeRights landlock.AccessFSSet = llsys.AccessFSReadFile | llsys.AccessFSReadDir |
		llsys.AccessFSWriteFile | llsys.AccessFSTruncate | llsys.AccessFSRemoveFile |
		llsys.AccessFSMakeReg | llsys.AccessFSMakeSock
	// krunKVMRights: open the KVM device for reading and writing, and
	// use its ioctl calls.
	krunKVMRights landlock.AccessFSSet = llsys.AccessFSReadFile | llsys.AccessFSWriteFile | llsys.AccessFSIoctlDev
)

// krunLandlockRules returns the Landlock rules of j for a kernel with the
// Landlock ABI version abi.
//
// The refer right (ABI 2) lets virtio-fs move a file to another folder of
// a share. On ABI 1, go-landlock cannot grant it and would then apply no
// Landlock at all. Thus the rules have the refer right only from ABI 2. On
// ABI 1, the guest gets EXDEV when it moves a file between folders, and
// programs such as mv then copy the file.
func krunLandlockRules(j krunJail, abi int) []landlock.Rule {
	share := landlock.PathAccess(krunShareRights, j.rwDirs...)
	if abi >= 2 {
		share = share.WithRefer()
	}
	rules := []landlock.Rule{
		landlock.PathAccess(krunLibRights, j.libs...),
		landlock.PathAccess(krunRuntimeRights, j.runtimeDir),
		// The probe applies the jail also on a host with no KVM.
		landlock.PathAccess(krunKVMRights, j.kvm).IgnoreIfMissing(),
	}
	if len(j.roFiles) > 0 {
		rules = append(rules, landlock.PathAccess(krunROFileRights, j.roFiles...))
	}
	if len(j.rwFiles) > 0 {
		rules = append(rules, landlock.PathAccess(krunRWFileRights, j.rwFiles...))
	}
	if len(j.roDirs) > 0 {
		rules = append(rules, landlock.PathAccess(krunRODirRights, j.roDirs...))
	}
	if len(j.rwDirs) > 0 {
		rules = append(rules, share)
	}
	return append(rules, psxRules()...)
}

// krunRootCaps are the capabilities that the helper of a root daemon keeps.
// virtio-fs needs them to make guest files with the owner that the guest
// asks for: it changes the user and group IDs of its thread for each
// request. With no CAP_SETUID, libkrun refuses each write of a guest user
// other than root and the host user. The helper of a rootless daemon keeps
// no capabilities: its user namespace maps only one user ID.
const krunRootCaps = 1<<unix.CAP_CHOWN | 1<<unix.CAP_DAC_OVERRIDE | 1<<unix.CAP_FOWNER |
	1<<unix.CAP_FSETID | 1<<unix.CAP_SETGID | 1<<unix.CAP_SETUID

// krunDeniedSyscalls are the calls of deniedSyscalls that libkrun needs
// after the jail. virtio-fs makes links, FIFOs and sockets for the guest,
// and the vsock device listens on the agent socket. krunSeccompPolicy
// allows these calls with conditions.
var krunDeniedSyscalls = []string{"symlinkat", "linkat", "mknodat", "mknod", "socket", "bind", "listen"}

// krunSeccompPolicy returns the seccomp policy of the libkrun helper
// process pid, and the audit architecture of the native system calls. It
// is the policy of the gVisor helper (seccompPolicy) with these changes:
//
//   - symlinkat, linkat, bind and listen are allowed.
//   - socket is allowed only for AF_UNIX, and not for datagram sockets.
//     With sendto, a datagram socket could send to a Unix socket of the
//     host without connect. libkrun makes only stream sockets: the vsock
//     device listens on the agent socket.
//   - mknodat and mknod are allowed, but not for device nodes.
//   - connect and socketpair stay denied: libkrun gets the network card as
//     a connected descriptor.
//
// In log mode, the filter allows each native system call that it would
// refuse, and the kernel logs the call (SECCOMP_RET_LOG). Use the log mode
// only to find the system calls that a new libkrun needs. The guard for
// the calls of other architectures stays (see archGuard): libkrun makes no
// such call.
func krunSeccompPolicy(pid int, logMode bool) (seccomp.Policy, uint32, error) {
	p, archID, err := seccompPolicy(pid)
	if err != nil {
		return p, 0, err
	}
	info, err := arch.GetInfo("")
	if err != nil {
		return seccomp.Policy{}, 0, fmt.Errorf("seccomp: %w", err)
	}
	// seccompPolicy returns one group of denied calls (and clone3, which
	// fails with ENOSYS).
	deny := &p.Syscalls[0]
	deny.Names = slices.DeleteFunc(slices.Clone(deny.Names), func(n string) bool {
		return slices.Contains(krunDeniedSyscalls, n)
	})
	// A device node has S_IFCHR or S_IFBLK in its mode. Both types have the
	// bit S_IFCHR, and the types that libkrun makes (S_IFREG, S_IFIFO and
	// S_IFSOCK) do not have it.
	if _, ok := info.SyscallNames["mknodat"]; ok {
		deny.NamesWithCondtions = append(deny.NamesWithCondtions, seccomp.NameWithConditions{
			Name:       "mknodat",
			Conditions: []seccomp.Condition{{Argument: 2, Operation: seccomp.BitsSet, Value: unix.S_IFCHR}},
		})
	}
	if _, ok := info.SyscallNames["mknod"]; ok {
		deny.NamesWithCondtions = append(deny.NamesWithCondtions, seccomp.NameWithConditions{
			Name:       "mknod",
			Conditions: []seccomp.Condition{{Argument: 1, Operation: seccomp.BitsSet, Value: unix.S_IFCHR}},
		})
	}
	// Each entry denies the call alone. SOCK_DGRAM and SOCK_RAW have the bit
	// SOCK_DGRAM in the type; SOCK_STREAM and SOCK_SEQPACKET, which need
	// connect to send, and the flags SOCK_NONBLOCK and SOCK_CLOEXEC do not.
	deny.NamesWithCondtions = append(deny.NamesWithCondtions,
		seccomp.NameWithConditions{
			Name:       "socket",
			Conditions: []seccomp.Condition{{Argument: 0, Operation: seccomp.NotEqual, Value: unix.AF_UNIX}},
		},
		seccomp.NameWithConditions{
			Name:       "socket",
			Conditions: []seccomp.Condition{{Argument: 1, Operation: seccomp.BitsSet, Value: unix.SOCK_DGRAM}},
		})
	if logMode {
		for i := range p.Syscalls {
			p.Syscalls[i].Action = seccomp.ActionLog
		}
	}
	return p, archID, nil
}

// applyKrunJail restricts the libkrun helper (all threads) and the threads
// that libkrun starts later:
//
//   - Landlock: only the rules of krunLandlockRules; no TCP or UDP; no
//     connections to abstract Unix sockets and no signals outside the
//     helper (ABI 6).
//   - Capabilities: krunRootCaps for a root helper, else none.
//   - seccomp: krunSeccompPolicy.
//
// It returns the Landlock ABI version of the kernel, 0 when the kernel has
// no Landlock. A root helper needs Landlock (errNoLandlock).
func applyKrunJail(j krunJail) (int, error) {
	abi, err := llsys.LandlockGetABIVersion()
	if err != nil || abi < 0 {
		abi = 0
	}
	if abi < 1 && j.root {
		return 0, errNoLandlock
	}
	ll := landlock.Config{
		HandledAccessFS:  landlock.V11.HandledAccessFS,
		HandledAccessNet: landlock.V11.HandledAccessNet,
		Scoped:           llsys.ScopeAbstractUnixSocket | llsys.ScopeSignal,
	}.BestEffort()
	defer holdPsxTaskDir()()
	if err := ll.Restrict(krunLandlockRules(j, abi)...); err != nil {
		return abi, fmt.Errorf("landlock: %w", err)
	}
	var keep uint32
	if j.root {
		keep = krunRootCaps
	}
	if err := dropCapabilitiesExcept(keep); err != nil {
		return abi, fmt.Errorf("drop capabilities: %w", err)
	}
	p, archID, err := krunSeccompPolicy(os.Getpid(), j.seccompLog)
	if err != nil {
		return abi, err
	}
	if err := loadSeccomp(p, archID); err != nil {
		return abi, fmt.Errorf("seccomp: %w", err)
	}
	return abi, nil
}

// dropCapabilitiesExcept removes all capabilities but keep from the
// effective, permitted, inheritable, ambient and bounding sets of all
// threads. keep holds capabilities below 32 only.
func dropCapabilitiesExcept(keep uint32) error {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var cur [2]unix.CapUserData
	if err := unix.Capget(&hdr, &cur[0]); err != nil {
		return err
	}
	// The bounding set needs CAP_SETPCAP. Without it, the bounding set
	// stays; it matters only for an execve, which seccomp stops.
	for c := 0; c < 64; c++ {
		if c < 32 && keep&(1<<c) != 0 {
			continue
		}
		_, _, e := psx.Syscall3(unix.SYS_PRCTL, unix.PR_CAPBSET_DROP, uintptr(c), 0)
		if e == unix.EINVAL || e == unix.EPERM {
			break // No capability c, or no CAP_SETPCAP.
		}
		if e != 0 {
			return fmt.Errorf("drop capability %d from the bounding set: %w", c, e)
		}
	}
	_, _, _ = psx.Syscall6(unix.SYS_PRCTL, unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0, 0)
	k := cur[0].Permitted & keep
	set := [2]unix.CapUserData{{Effective: k, Permitted: k}}
	hdr = unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	_, _, e := psx.Syscall3(unix.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&set[0])), 0)
	runtime.KeepAlive(&hdr)
	runtime.KeepAlive(&set)
	if e != 0 {
		return fmt.Errorf("capset: %w", e)
	}
	return nil
}
