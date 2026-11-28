package vmm

import (
	"fmt"
	"runtime"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"github.com/landlock-lsm/go-landlock/landlock"
	"golang.org/x/sys/unix"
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
	"io_uring_register", "keyctl", "add_key", "request_key",
	// Mounts, namespaces and the root folder.
	"mount", "umount2", "umount", "pivot_root", "chroot", "unshare", "setns",
	"fsopen", "fsconfig", "fsmount", "fspick", "move_mount", "open_tree", "mount_setattr",
	// Other processes.
	"ptrace", "process_vm_readv", "process_vm_writev", "process_madvise", "pidfd_getfd", "kcmp",
	// File handles that ignore the folder permissions.
	"open_by_handle_at", "name_to_handle_at",
	// New programs: after the jail the helper only signals runsc.
	"execve", "execveat",
	// New sockets and connections: the helper only accepts on helper.sock,
	// which it made before the jail. This also stops connections to Unix
	// sockets of the user, which Landlock checks only from ABI 9, and
	// Multipath TCP, which Landlock does not check.
	"socket", "connect", "bind", "listen",
	// System settings.
	"acct", "quotactl", "quotactl_fd", "settimeofday", "clock_settime", "clock_adjtime",
	"adjtimex", "sethostname", "setdomainname", "syslog", "vhangup", "iopl", "ioperm",
	"uselib", "nfsservctl", "lookup_dcookie", "personality",
}

// cloneNamespaceFlags are the clone flags that make namespaces. A clone with
// any of them fails.
const cloneNamespaceFlags = unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS |
	unix.CLONE_NEWIPC | unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET

// errnoENOSYS makes clone3 fail with ENOSYS, so that callers use clone, whose
// flags the filter can check.
const actionENOSYS = seccomp.ActionErrno | seccomp.Action(unix.ENOSYS)

// applyJail restricts the helper process (all threads) and its future
// children:
//
//   - Landlock: read and write only in rwDirs; no TCP bind or connect (and no
//     UDP on kernels with Landlock ABI 10). There are no IPC scopes, so that
//     the helper can still signal the runsc processes.
//   - seccomp: the system calls in deniedSyscalls fail (no new sockets, no
//     mounts, no namespaces, no exec), and so do clone with namespace flags
//     and clone3.
//
// Landlock is best effort: on an old kernel it restricts what it can.
func applyJail(rwDirs []string) error {
	ll := landlock.Config{
		HandledAccessFS:  landlock.V11.HandledAccessFS,
		HandledAccessNet: landlock.V11.HandledAccessNet,
	}.BestEffort()
	if err := ll.Restrict(landlock.RWDirs(rwDirs...)); err != nil {
		return fmt.Errorf("landlock: %w", err)
	}
	f, err := seccompFilter()
	if err != nil {
		return err
	}
	if err := seccomp.LoadFilter(f); err != nil {
		return fmt.Errorf("seccomp: %w", err)
	}
	return nil
}

func seccompFilter() (seccomp.Filter, error) {
	info, err := arch.GetInfo("")
	if err != nil {
		return seccomp.Filter{}, fmt.Errorf("seccomp: %w", err)
	}
	var names []string
	for _, n := range deniedSyscalls {
		if _, ok := info.SyscallNames[n]; ok {
			names = append(names, n)
		}
	}
	groups := []seccomp.SyscallGroup{{Action: seccomp.ActionErrno, Names: names}}
	if _, ok := info.SyscallNames["clone3"]; ok {
		groups = append(groups, seccomp.SyscallGroup{Action: actionENOSYS, Names: []string{"clone3"}})
	}
	// The flags are the first clone argument on amd64 and arm64.
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		groups = append(groups, seccomp.SyscallGroup{
			Action: seccomp.ActionErrno,
			NamesWithCondtions: []seccomp.NameWithConditions{{
				Name:       "clone",
				Conditions: []seccomp.Condition{{Argument: 0, Operation: seccomp.BitsSet, Value: cloneNamespaceFlags}},
			}},
		})
	}
	return seccomp.Filter{
		NoNewPrivs: true,
		Flag:       seccomp.FilterFlagTSync,
		Policy:     seccomp.Policy{DefaultAction: seccomp.ActionAllow, Syscalls: groups},
	}, nil
}
