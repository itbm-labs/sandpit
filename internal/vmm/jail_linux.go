package vmm

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"unsafe"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
	"kernel.org/pub/linux/libs/security/libcap/psx"
)

// deniedSyscalls are the system calls that the helper never needs after its
// set-up. The seccomp filter makes them fail with EPERM. The list holds
// names for all architectures; names that the current architecture does not
// have are skipped.
var deniedSyscalls = []string{
	// Kernel modules, kexec, reboot and swap.
	"init_module", "finit_module", "delete_module", "create_module",
	"kexec_load", "kexec_file_load", "reboot", "swapon", "swapoff",
	// Kernel interfaces with a large attack surface.
	"bpf", "perf_event_open", "userfaultfd", "io_uring_setup", "io_uring_enter",
	"io_uring_register", "keyctl", "add_key", "request_key", "fanotify_init",
	// Mounts, namespaces and the root folder.
	"mount", "umount2", "umount", "pivot_root", "chroot", "unshare", "setns",
	"fsopen", "fsconfig", "fsmount", "fspick", "move_mount", "open_tree", "mount_setattr",
	// Other processes. The helper signals only the runsc processes, through
	// the pidfds that it opened before the jail (see ownPIDSyscalls).
	"ptrace", "process_vm_readv", "process_vm_writev", "process_madvise", "pidfd_getfd", "kcmp",
	"pidfd_open", "tkill", "setpriority", "ioprio_set", "sched_setaffinity", "sched_setscheduler",
	"sched_setparam", "sched_setattr", "migrate_pages", "move_pages",
	// File handles that ignore the folder permissions.
	"open_by_handle_at", "name_to_handle_at",
	// New programs and processes: after the jail the helper only signals
	// runsc, so a helper that was taken over cannot leave a process behind.
	// (clone without CLONE_THREAD fails too, see seccompPolicy.)
	"execve", "execveat", "fork", "vfork",
	// Device nodes, FIFOs and links. The daemon reads the runtime folder of
	// the helper, so a link there must not lead it out of the folder.
	"mknod", "mknodat", "symlink", "symlinkat", "link", "linkat",
	// New sockets and connections: the helper only accepts on helper.sock,
	// which it made before the jail. This also stops connections to Unix
	// sockets of the user, which Landlock checks only from ABI 9, and
	// Multipath TCP, which Landlock does not check. A socket pair could
	// send datagrams to a Unix socket of the host with sendto.
	"socket", "connect", "bind", "listen", "socketpair",
	// IPC objects of the host, which Landlock does not cover.
	"shmget", "shmat", "shmctl", "msgget", "msgsnd", "msgrcv", "msgctl",
	"semget", "semop", "semtimedop", "semctl",
	"mq_open", "mq_unlink", "mq_timedsend", "mq_timedreceive", "mq_notify", "mq_getsetattr",
	// System settings.
	"acct", "quotactl", "quotactl_fd", "settimeofday", "clock_settime", "clock_adjtime",
	"adjtimex", "sethostname", "setdomainname", "syslog", "vhangup", "iopl", "ioperm",
	"uselib", "nfsservctl", "lookup_dcookie", "personality",
}

// ownPIDSyscalls are the system calls that signal the process (or thread
// group) in their first argument. They fail for all processes but the
// helper itself: the Go runtime signals its own threads with them.
var ownPIDSyscalls = []string{"kill", "tgkill", "rt_sigqueueinfo", "rt_tgsigqueueinfo"}

// cloneNamespaceFlags are the clone flags that make namespaces. A clone with
// any of them fails.
const cloneNamespaceFlags = unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS |
	unix.CLONE_NEWIPC | unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET

// errnoENOSYS makes clone3 fail with ENOSYS, so that callers use clone, whose
// flags the filter can check.
const actionENOSYS = seccomp.ActionErrno | seccomp.Action(unix.ENOSYS)

// actionEPERM is the result of a denied system call.
const actionEPERM = seccomp.ActionErrno | seccomp.Action(unix.EPERM)

// jailRights are the Landlock rights of the helper in its folders: it reads,
// writes, makes and removes files and folders. It cannot make device nodes,
// links, FIFOs or sockets there, and it cannot execute files.
const jailRights landlock.AccessFSSet = llsys.AccessFSReadFile | llsys.AccessFSReadDir |
	llsys.AccessFSWriteFile | llsys.AccessFSTruncate | llsys.AccessFSRemoveDir |
	llsys.AccessFSRemoveFile | llsys.AccessFSMakeDir | llsys.AccessFSMakeReg

// keptCaps are the capabilities that the helper keeps after its jail.
// CAP_KILL lets it signal the sandbox process of runsc, which runs as
// nobody; the seccomp filter limits the signals to the pidfds of the runsc
// processes.
const keptCaps = 1 << unix.CAP_KILL

// errNoLandlock is the jail error of a helper that needs Landlock on a
// kernel that does not have it.
var errNoLandlock = errors.New("the kernel has no Landlock, so the helper of a daemon that runs as root " +
	"would have the file access of root; use Linux 5.13 or later with landlock in the list of " +
	"security modules (CONFIG_LSM or the lsm= boot option), or run the daemon as your user")

// applyJail restricts the helper process (all threads) and its future
// children:
//
//   - Landlock: only the rights in jailRights, and only in rwDirs; no TCP
//     bind or connect (and no UDP on kernels with Landlock ABI 10). There
//     are no IPC scopes, so that the helper can still signal the runsc
//     processes.
//   - Capabilities: all but CAP_KILL go, in all threads.
//   - seccomp: the system calls in deniedSyscalls fail (no new sockets, no
//     mounts, no namespaces, no exec, no new processes, no device nodes or
//     links), and so do clone with namespace flags or without
//     CLONE_THREAD, clone3, signals to other processes, and every system
//     call of another architecture (for example i386 calls through int
//     0x80 on amd64).
//
// It returns the Landlock ABI version of the kernel, 0 when the kernel has
// no Landlock. Landlock is best effort: on an old kernel it restricts what
// it can, and with no Landlock only the capabilities and seccomp apply.
// With needLandlock, applyJail fails when the kernel has no Landlock.
func applyJail(rwDirs []string, needLandlock bool) (int, error) {
	abi, err := llsys.LandlockGetABIVersion()
	if err != nil || abi < 0 {
		abi = 0
	}
	if abi < 1 && needLandlock {
		return 0, errNoLandlock
	}
	ll := landlock.Config{
		HandledAccessFS:  landlock.V11.HandledAccessFS,
		HandledAccessNet: landlock.V11.HandledAccessNet,
	}.BestEffort()
	rules := append([]landlock.Rule{landlock.PathAccess(jailRights, rwDirs...)}, psxRules()...)
	defer holdPsxTaskDir()()
	if err := ll.Restrict(rules...); err != nil {
		return abi, fmt.Errorf("landlock: %w", err)
	}
	if err := dropCapabilities(); err != nil {
		return abi, fmt.Errorf("drop capabilities: %w", err)
	}
	p, archID, err := seccompPolicy(os.Getpid())
	if err != nil {
		return abi, err
	}
	if err := loadSeccomp(p, archID); err != nil {
		return abi, fmt.Errorf("seccomp: %w", err)
	}
	return abi, nil
}

// dropCapabilities removes all capabilities but keptCaps from the
// effective, permitted, inheritable, ambient and bounding sets of all
// threads.
func dropCapabilities() error {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var cur [2]unix.CapUserData
	if err := unix.Capget(&hdr, &cur[0]); err != nil {
		return err
	}
	// The bounding set: it needs CAP_SETPCAP. Without it, the bounding
	// set stays; it matters only for an execve, which seccomp stops.
	for c := 0; c < 64; c++ {
		if c == unix.CAP_KILL {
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
	// Ambient capabilities exist from Linux 4.3; an older kernel has none.
	_, _, _ = psx.Syscall6(unix.SYS_PRCTL, unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0, 0)
	keep := cur[0].Permitted & keptCaps
	set := [2]unix.CapUserData{{Effective: keep, Permitted: keep}}
	hdr = unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	_, _, e := psx.Syscall3(unix.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&set[0])), 0)
	runtime.KeepAlive(&hdr)
	runtime.KeepAlive(&set)
	if e != 0 {
		return fmt.Errorf("capset: %w", e)
	}
	return nil
}

// seccompPolicy returns the seccomp policy of the helper process pid, and
// the audit architecture of the native system calls.
func seccompPolicy(pid int) (seccomp.Policy, uint32, error) {
	info, err := arch.GetInfo("")
	if err != nil {
		return seccomp.Policy{}, 0, fmt.Errorf("seccomp: %w", err)
	}
	var names []string
	for _, n := range deniedSyscalls {
		if _, ok := info.SyscallNames[n]; ok {
			names = append(names, n)
		}
	}
	var conds []seccomp.NameWithConditions
	for _, n := range ownPIDSyscalls {
		if _, ok := info.SyscallNames[n]; ok {
			conds = append(conds, seccomp.NameWithConditions{
				Name:       n,
				Conditions: []seccomp.Condition{{Argument: 0, Operation: seccomp.NotEqual, Value: uint64(pid)}},
			})
		}
	}
	// prlimit64 with PID 0 or the own PID changes the helper itself.
	if _, ok := info.SyscallNames["prlimit64"]; ok {
		conds = append(conds, seccomp.NameWithConditions{
			Name: "prlimit64",
			Conditions: []seccomp.Condition{
				{Argument: 0, Operation: seccomp.NotEqual, Value: 0},
				{Argument: 0, Operation: seccomp.NotEqual, Value: uint64(pid)},
			},
		})
	}
	// The flags are the first clone argument on amd64 and arm64. A clone
	// without CLONE_THREAD makes a process, not a thread of the Go
	// runtime.
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		conds = append(conds,
			seccomp.NameWithConditions{
				Name:       "clone",
				Conditions: []seccomp.Condition{{Argument: 0, Operation: seccomp.BitsSet, Value: cloneNamespaceFlags}},
			},
			seccomp.NameWithConditions{
				Name:       "clone",
				Conditions: []seccomp.Condition{{Argument: 0, Operation: seccomp.BitsNotSet, Value: unix.CLONE_THREAD}},
			})
	}
	groups := []seccomp.SyscallGroup{{Action: seccomp.ActionErrno, Names: names, NamesWithCondtions: conds}}
	if _, ok := info.SyscallNames["clone3"]; ok {
		groups = append(groups, seccomp.SyscallGroup{Action: actionENOSYS, Names: []string{"clone3"}})
	}
	return seccomp.Policy{DefaultAction: seccomp.ActionAllow, Syscalls: groups}, uint32(info.ID), nil
}

// archGuard returns the first instructions of the filter: a system call of
// another architecture than archID fails with EPERM. The program of
// go-seccomp-bpf allows such calls (it sends them to its default action),
// so without the guard, i386 calls through int 0x80 on amd64 would pass
// all the rules. The x32 ABI has the native architecture; go-seccomp-bpf
// refuses it.
func archGuard(archID uint32) []bpf.Instruction {
	return []bpf.Instruction{
		bpf.LoadAbsolute{Off: 4, Size: 4}, // seccomp_data.arch
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: archID, SkipTrue: 1},
		bpf.RetConstant{Val: uint32(actionEPERM)},
	}
}

// seccompProgram assembles the filter program: the architecture guard, then
// the policy. The relative jumps of the policy program do not change.
func seccompProgram(p seccomp.Policy, archID uint32) ([]bpf.RawInstruction, error) {
	insts, err := p.Assemble()
	if err != nil {
		return nil, err
	}
	raw, err := bpf.Assemble(append(archGuard(archID), insts...))
	if err != nil {
		return nil, err
	}
	if len(raw) > unix.BPF_MAXINSNS {
		return nil, fmt.Errorf("the filter has %d instructions, more than %d", len(raw), unix.BPF_MAXINSNS)
	}
	return raw, nil
}

// loadSeccomp sets no_new_privs and loads the filter for all threads.
func loadSeccomp(p seccomp.Policy, archID uint32) error {
	raw, err := seccompProgram(p, archID)
	if err != nil {
		return err
	}
	filter := make([]unix.SockFilter, len(raw))
	for i, r := range raw {
		filter[i] = unix.SockFilter{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	// The seccomp call needs no_new_privs on the calling thread; with
	// TSYNC, the kernel sets it on the other threads.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("set no_new_privs: %w", err)
	}
	r, _, e := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog)))
	runtime.KeepAlive(filter)
	if e != 0 {
		return e
	}
	if r != 0 {
		// With TSYNC, a positive result is a thread that cannot take the
		// filter.
		return fmt.Errorf("thread %d cannot take the filter", r)
	}
	return nil
}
