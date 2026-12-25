//go:build linux && (amd64 || arm64)

package agent

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The confinement of the workload (guestproto.KitConfine).
//
// kit.start calls applyConfine after the kit files and the kit steps, and
// before the startup hooks. From then on, each process of the workload
// starts in the confinement: the startup hooks, the background hooks, the
// agent session and each exec session. The install hooks run before
// kit.start, so the confinement does not apply to them.
//
// applyConfine starts the holder. The holder is sandpit-init again, with
// the program name confineProgram, in a new mount namespace. With
// KitPIDNSChild, it is also in a new PID namespace, where it is PID 1. The
// holder prepares the mount namespace:
//
//   - With KitPIDNSChild, it mounts a new /proc, which shows only the
//     processes of the new PID namespace.
//   - Without privileged@1 (KitSeccompOff), it puts a small /dev in place
//     of the /dev of the guest. The small /dev has null, zero, full,
//     random, urandom, tty, ptmx, pts, shm, mqueue, the usual links, and
//     the devices of Confine.Devices. It hides some files of /proc, and it
//     makes /proc/sys, /sys and /sys/fs/cgroup read-only.
//
// Then the holder waits. In the new PID namespace, it collects the exit
// status of the orphan processes. It stops when the guest agent stops. It
// also stops after a SIGTERM, which a shutdown of the guest agent sends to
// each process: at once without a new PID namespace, and in the new PID
// namespace when no other process of the namespace is left. Thus a
// shutdown does not wait for the holder until its time limit.
//
// Each process of the workload starts through the shim. The shim is
// sandpit-init again, with the program name confineProgram, as root. It
// joins the namespaces of the holder, removes from the bounding set each
// capability that Confine.Caps does not keep, clears the inheritable and
// ambient sets, loads the seccomp filter (KitSeccompDefault), and starts
// the command with the user of the request. The shim stays in the
// session and in the process group of the command, so that a signal to
// the process group gets to the command. A command with a terminal is
// different: it gets its own process group in the foreground of the
// terminal, because in a new PID namespace it cannot see the process
// group of the shim, and a shell with job control then does not start.
// The shim sends the termination signals that it gets to that process
// group, and when the shim stops, the terminal sends SIGHUP to the
// foreground process group. The shim then waits for the
// command and gives its exit code as its own exit code. The shim tells
// the guest agent through a pipe that the command started, or why it did
// not start, so that an error comes back to the caller at once.
//
// The default seccomp filter refuses the system calls that the default
// Docker profile refuses: the calls of the kernel keys, of kernel modules,
// of mounts and namespaces, of the system clock, io_uring, vsock sockets
// and old calls.
// A capability in Confine.Caps permits the calls that need it, as in the
// Docker profile. clone3 gives ENOSYS without CAP_SYS_ADMIN, so that the C
// library uses clone, whose flags the filter can read. A system call of
// another architecture (for example i386 on amd64) gives EPERM.
//
// The capabilities and the seccomp filter are defence in depth. The
// sandbox (gVisor or the virtual machine) is the boundary of isolation.
//
// No log line or error of the confinement holds a command, an argument
// or an environment value.

// confineProgram is the program name of the holder and of the shim.
const confineProgram = "sandpit-confine"

const (
	// confineRoleHolder and confineRoleExec are the values of
	// confineConfig.Role.
	confineRoleHolder = "holder"
	confineRoleExec   = "exec"

	// maxConfineConfig is the largest config that the holder and the shim
	// read, in bytes.
	maxConfineConfig = 64 << 10
	// maxConfineGroups is the largest number of supplementary groups.
	maxConfineGroups = 1024
	// maxConfineFiles is the largest number of files that a process of the
	// workload gets.
	maxConfineFiles = 64
	// confineStartTimeout is how long the guest agent waits for the report
	// of the holder or of the shim.
	confineStartTimeout = 30 * time.Second
	// confineFailExit is the exit code of a holder or a shim that failed.
	confineFailExit = 125
)

// Stages of a confinement report. Each value names the step that failed.
const (
	confineStageOK = iota
	confineStageConfig
	confineStagePropagation
	confineStageProc
	confineStageDev
	confineStageDevice
	confineStageMask
	confineStageSys
	confineStageJoinFS
	confineStageJoinMount
	confineStageJoinPID
	confineStageCaps
	confineStageSeccomp
	confineStageStart
)

var confineStageText = map[uint32]string{
	confineStageConfig:      "read the configuration",
	confineStagePropagation: "make a private mount namespace",
	confineStageProc:        "mount /proc",
	confineStageDev:         "make /dev",
	confineStageDevice:      "add a device",
	confineStageMask:        "hide files of /proc",
	confineStageSys:         "make /sys read-only",
	confineStageJoinFS:      "unshare the file system attributes",
	confineStageJoinMount:   "join the mount namespace",
	confineStageJoinPID:     "join the PID namespace",
	confineStageCaps:        "set the capabilities",
	confineStageSeccomp:     "load the seccomp filter",
	confineStageStart:       "start the command",
}

// confineConfig is the configuration of the holder or of the shim. The
// guest agent writes it as JSON to a pipe.
type confineConfig struct {
	// Role is confineRoleHolder or confineRoleExec.
	Role string `json:"role"`
	// PIDNS is true for a new PID namespace (KitPIDNSChild).
	PIDNS bool `json:"pidns,omitempty"`

	// Privileged keeps the /dev, the /proc and the /sys of the guest
	// (holder only).
	Privileged bool `json:"privileged,omitempty"`
	// Devices are the guest devices of the workload (holder only).
	Devices []string `json:"devices,omitempty"`
	// Stage is the folder where the holder makes the small /dev before it
	// moves it to /dev (holder only).
	Stage string `json:"stage,omitempty"`

	// Path is the absolute path of the command (exec only).
	Path string `json:"path,omitempty"`
	// Dir is the working folder of the command (exec only).
	Dir string `json:"dir,omitempty"`
	// Cred is the user of the command. Nil keeps the user of the shim
	// (exec only).
	Cred *confineCred `json:"cred,omitempty"`
	// Files is the number of files of the command (exec only).
	Files int `json:"files,omitempty"`
	// Keep is the bit set of the capabilities that stay in the bounding
	// set (exec only).
	Keep uint64 `json:"keep,omitempty"`
	// Seccomp is true for the default seccomp filter (exec only).
	Seccomp bool `json:"seccomp,omitempty"`
	// Foreground puts the command in a new process group in the
	// foreground of the controlling terminal, the file Ctty of the command
	// (exec only).
	Foreground bool `json:"foreground,omitempty"`
	Ctty       int  `json:"ctty,omitempty"`
}

// confineCred is the user of a command.
type confineCred struct {
	UID         uint32   `json:"uid"`
	GID         uint32   `json:"gid"`
	Groups      []uint32 `json:"groups,omitempty"`
	NoSetGroups bool     `json:"no_set_groups,omitempty"`
}

// decodeConfineConfig reads and checks a configuration. data comes from
// the guest agent, but the decoder does not trust it: it refuses unknown
// fields, values out of range and paths that are not clean.
func decodeConfineConfig(data []byte) (confineConfig, error) {
	var c confineConfig
	if len(data) > maxConfineConfig {
		return c, errors.New("the configuration is too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return confineConfig{}, errors.New("the configuration is not valid JSON")
	}
	if dec.More() {
		return confineConfig{}, errors.New("the configuration has data after the JSON value")
	}
	if err := c.check(); err != nil {
		return confineConfig{}, err
	}
	return c, nil
}

// check checks the values of a configuration.
func (c confineConfig) check() error {
	switch c.Role {
	case confineRoleHolder:
		if len(c.Devices) > 64 {
			return errors.New("the configuration has too many devices")
		}
		for _, d := range c.Devices {
			if !confinePathOK(d) || !strings.HasPrefix(d, "/dev/") {
				return errors.New("a device path is not a clean path in /dev")
			}
		}
		if !confinePathOK(c.Stage) {
			return errors.New("the stage folder is not a clean absolute path")
		}
	case confineRoleExec:
		if !confinePathOK(c.Path) {
			return errors.New("the command path is not a clean absolute path")
		}
		if c.Dir != "" && (len(c.Dir) > 4096 || strings.IndexByte(c.Dir, 0) >= 0) {
			return errors.New("the working folder is not valid")
		}
		if c.Files < 0 || c.Files > maxConfineFiles {
			return errors.New("the number of files is out of range")
		}
		if c.Cred != nil && len(c.Cred.Groups) > maxConfineGroups {
			return errors.New("the configuration has too many groups")
		}
		if c.Ctty < 0 || (c.Foreground && c.Ctty >= c.Files) || (!c.Foreground && c.Ctty != 0) {
			return errors.New("the terminal file is out of range")
		}
	default:
		return errors.New("the configuration has no known role")
	}
	return nil
}

// confinePathOK tells that p is a clean absolute path with no NUL byte.
func confinePathOK(p string) bool {
	return len(p) > 1 && len(p) <= 4096 && p[0] == '/' && path.Clean(p) == p && strings.IndexByte(p, 0) < 0
}

// confineReport is the report of the holder or of the shim: the stage
// that failed (confineStageOK for success), the errno, and the index of
// the device for confineStageDevice.
type confineReport struct {
	Stage, Errno, Index uint32
}

const confineReportSize = 12

func (r confineReport) bytes() []byte {
	b := make([]byte, confineReportSize)
	binary.LittleEndian.PutUint32(b[0:], r.Stage)
	binary.LittleEndian.PutUint32(b[4:], r.Errno)
	binary.LittleEndian.PutUint32(b[8:], r.Index)
	return b
}

func parseConfineReport(b []byte) (confineReport, bool) {
	if len(b) != confineReportSize {
		return confineReport{}, false
	}
	r := confineReport{
		Stage: binary.LittleEndian.Uint32(b[0:]),
		Errno: binary.LittleEndian.Uint32(b[4:]),
		Index: binary.LittleEndian.Uint32(b[8:]),
	}
	if r.Stage > confineStageStart || r.Errno > 4095 {
		return confineReport{}, false
	}
	return r, true
}

// readConfineReport reads a report with a time limit.
func readConfineReport(f *os.File) (confineReport, error) {
	_ = f.SetReadDeadline(time.Now().Add(confineStartTimeout))
	b := make([]byte, confineReportSize)
	if _, err := io.ReadFull(f, b); err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return confineReport{}, errors.New("the confinement did not answer in time")
		}
		return confineReport{}, errors.New("the confinement stopped before it answered")
	}
	r, ok := parseConfineReport(b)
	if !ok {
		return confineReport{}, errors.New("the confinement sent a report that is not valid")
	}
	return r, nil
}

// err converts a report to an error. devices are the device paths of the
// holder, for confineStageDevice.
func (r confineReport) err(devices []string) error {
	errno := syscall.Errno(r.Errno)
	switch r.Stage {
	case confineStageOK:
		return nil
	case confineStageStart:
		// The same error as a process that starts without the
		// confinement.
		return errno
	case confineStageDevice:
		if int(r.Index) < len(devices) {
			return fmt.Errorf("the confinement cannot give the workload the device %s: %w", devices[r.Index], errno)
		}
	}
	return fmt.Errorf("the confinement failed: %s: %w", confineStageText[r.Stage], errno)
}

// writeConfineReport writes a report. err is nil for success.
func writeConfineReport(f *os.File, stage uint32, err error, index int) {
	r := confineReport{Stage: stage, Index: uint32(index)}
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) && errno > 0 && errno <= 4095 {
			r.Errno = uint32(errno)
		} else {
			r.Errno = uint32(syscall.EIO)
		}
	}
	_, _ = f.Write(r.bytes())
}

// confineCaps maps the capability names to their numbers.
var confineCaps = map[string]int{
	"CAP_CHOWN":              unix.CAP_CHOWN,
	"CAP_DAC_OVERRIDE":       unix.CAP_DAC_OVERRIDE,
	"CAP_DAC_READ_SEARCH":    unix.CAP_DAC_READ_SEARCH,
	"CAP_FOWNER":             unix.CAP_FOWNER,
	"CAP_FSETID":             unix.CAP_FSETID,
	"CAP_KILL":               unix.CAP_KILL,
	"CAP_SETGID":             unix.CAP_SETGID,
	"CAP_SETUID":             unix.CAP_SETUID,
	"CAP_SETPCAP":            unix.CAP_SETPCAP,
	"CAP_LINUX_IMMUTABLE":    unix.CAP_LINUX_IMMUTABLE,
	"CAP_NET_BIND_SERVICE":   unix.CAP_NET_BIND_SERVICE,
	"CAP_NET_BROADCAST":      unix.CAP_NET_BROADCAST,
	"CAP_NET_ADMIN":          unix.CAP_NET_ADMIN,
	"CAP_NET_RAW":            unix.CAP_NET_RAW,
	"CAP_IPC_LOCK":           unix.CAP_IPC_LOCK,
	"CAP_IPC_OWNER":          unix.CAP_IPC_OWNER,
	"CAP_SYS_MODULE":         unix.CAP_SYS_MODULE,
	"CAP_SYS_RAWIO":          unix.CAP_SYS_RAWIO,
	"CAP_SYS_CHROOT":         unix.CAP_SYS_CHROOT,
	"CAP_SYS_PTRACE":         unix.CAP_SYS_PTRACE,
	"CAP_SYS_PACCT":          unix.CAP_SYS_PACCT,
	"CAP_SYS_ADMIN":          unix.CAP_SYS_ADMIN,
	"CAP_SYS_BOOT":           unix.CAP_SYS_BOOT,
	"CAP_SYS_NICE":           unix.CAP_SYS_NICE,
	"CAP_SYS_RESOURCE":       unix.CAP_SYS_RESOURCE,
	"CAP_SYS_TIME":           unix.CAP_SYS_TIME,
	"CAP_SYS_TTY_CONFIG":     unix.CAP_SYS_TTY_CONFIG,
	"CAP_MKNOD":              unix.CAP_MKNOD,
	"CAP_LEASE":              unix.CAP_LEASE,
	"CAP_AUDIT_WRITE":        unix.CAP_AUDIT_WRITE,
	"CAP_AUDIT_CONTROL":      unix.CAP_AUDIT_CONTROL,
	"CAP_SETFCAP":            unix.CAP_SETFCAP,
	"CAP_MAC_OVERRIDE":       unix.CAP_MAC_OVERRIDE,
	"CAP_MAC_ADMIN":          unix.CAP_MAC_ADMIN,
	"CAP_SYSLOG":             unix.CAP_SYSLOG,
	"CAP_WAKE_ALARM":         unix.CAP_WAKE_ALARM,
	"CAP_BLOCK_SUSPEND":      unix.CAP_BLOCK_SUSPEND,
	"CAP_AUDIT_READ":         unix.CAP_AUDIT_READ,
	"CAP_PERFMON":            unix.CAP_PERFMON,
	"CAP_BPF":                unix.CAP_BPF,
	"CAP_CHECKPOINT_RESTORE": unix.CAP_CHECKPOINT_RESTORE,
}

// confineKeepAll keeps all capabilities.
const confineKeepAll = ^uint64(0)

// confineKeep converts the capability names to a bit set. No names keep
// all capabilities. An unknown name is an error, so that the guest agent
// never gives the workload less confinement than the daemon asked for.
func confineKeep(names []string) (uint64, error) {
	if len(names) == 0 {
		return confineKeepAll, nil
	}
	var keep uint64
	for _, n := range names {
		c, ok := confineCaps[n]
		if !ok {
			return 0, fmt.Errorf("this guest does not know the capability %s", cleanConfineName(n))
		}
		keep |= 1 << c
	}
	return keep, nil
}

// cleanConfineName keeps only the characters of a capability name, and
// at most 40 of them.
func cleanConfineName(s string) string {
	b := make([]byte, 0, min(len(s), 40))
	for i := 0; i < len(s) && len(b) < 40; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' {
			b = append(b, c)
		}
	}
	return string(b)
}

func keeps(keep uint64, caps ...int) bool {
	for _, c := range caps {
		if keep&(1<<c) != 0 {
			return true
		}
	}
	return false
}

// confineAlwaysDenied are the system calls that the default filter always
// refuses: the kernel keys, which have no namespace, io_uring, and old
// calls. A name that the architecture does not have is ignored.
var confineAlwaysDenied = []string{
	"add_key", "keyctl", "request_key",
	"io_uring_setup", "io_uring_enter", "io_uring_register",
	"uselib", "ustat", "sysfs", "_sysctl", "nfsservctl",
	"create_module", "get_kernel_syms", "query_module",
}

// confineCapDenied are the system calls that the default filter refuses
// unless the workload keeps one of the capabilities.
var confineCapDenied = []struct {
	caps  []int
	names []string
}{
	{[]int{unix.CAP_SYS_ADMIN}, []string{
		"mount", "umount2", "pivot_root", "setns", "unshare",
		"fsopen", "fsconfig", "fsmount", "fspick", "move_mount", "open_tree", "mount_setattr",
		"fanotify_init", "quotactl", "quotactl_fd", "sethostname", "setdomainname",
		"lookup_dcookie", "name_to_handle_at", "swapon", "swapoff",
	}},
	{[]int{unix.CAP_SYS_ADMIN, unix.CAP_BPF}, []string{"bpf"}},
	{[]int{unix.CAP_SYS_ADMIN, unix.CAP_PERFMON}, []string{"perf_event_open"}},
	{[]int{unix.CAP_SYS_ADMIN, unix.CAP_SYSLOG}, []string{"syslog"}},
	{[]int{unix.CAP_SYS_BOOT}, []string{"reboot", "kexec_load", "kexec_file_load"}},
	{[]int{unix.CAP_SYS_MODULE}, []string{"init_module", "finit_module", "delete_module"}},
	{[]int{unix.CAP_SYS_PACCT}, []string{"acct"}},
	{[]int{unix.CAP_SYS_PTRACE}, []string{"userfaultfd", "kcmp", "pidfd_getfd", "process_madvise"}},
	{[]int{unix.CAP_SYS_RAWIO}, []string{"iopl", "ioperm"}},
	{[]int{unix.CAP_SYS_TIME}, []string{"settimeofday", "clock_settime", "clock_adjtime"}},
	{[]int{unix.CAP_SYS_TTY_CONFIG}, []string{"vhangup"}},
	{[]int{unix.CAP_SYS_NICE}, []string{"get_mempolicy", "mbind", "set_mempolicy", "set_mempolicy_home_node"}},
	{[]int{unix.CAP_DAC_READ_SEARCH}, []string{"open_by_handle_at"}},
	{[]int{unix.CAP_SYS_CHROOT}, []string{"chroot"}},
}

// confineCloneNS are the clone flags that make namespaces.
const confineCloneNS = unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS |
	unix.CLONE_NEWIPC | unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET

const (
	confineActionEPERM  = seccomp.ActionErrno | seccomp.Action(unix.EPERM)
	confineActionENOSYS = seccomp.ActionErrno | seccomp.Action(unix.ENOSYS)
)

// confinePolicy returns the default seccomp policy for the capabilities
// in keep, and the audit architecture. go-seccomp-bpf always assembles a
// policy for the architecture of the program.
func confinePolicy(keep uint64) (seccomp.Policy, uint32, error) {
	info, err := arch.GetInfo("")
	if err != nil {
		return seccomp.Policy{}, 0, err
	}
	var names []string
	add := func(list []string) {
		for _, n := range list {
			if _, ok := info.SyscallNames[n]; ok && !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	add(confineAlwaysDenied)
	for _, g := range confineCapDenied {
		if !keeps(keep, g.caps...) {
			add(g.names)
		}
	}
	group := seccomp.SyscallGroup{Action: confineActionEPERM, Names: names}
	groups := []seccomp.SyscallGroup{group}
	if !keeps(keep, unix.CAP_SYS_ADMIN) {
		// The flags are the first argument of clone on amd64 and arm64.
		groups[0].NamesWithCondtions = []seccomp.NameWithConditions{{
			Name:       "clone",
			Conditions: []seccomp.Condition{{Argument: 0, Operation: seccomp.BitsSet, Value: confineCloneNS}},
		}}
		if _, ok := info.SyscallNames["clone3"]; ok {
			groups = append(groups, seccomp.SyscallGroup{Action: confineActionENOSYS, Names: []string{"clone3"}})
		}
	}
	return seccomp.Policy{DefaultAction: seccomp.ActionAllow, Syscalls: groups}, uint32(info.ID), nil
}

// confineProgramBPF assembles the filter: first a guard that refuses the
// system calls of other architectures, then a rule that refuses vsock
// sockets, then the policy.
func confineProgramBPF(keep uint64) ([]bpf.RawInstruction, error) {
	p, archID, err := confinePolicy(keep)
	if err != nil {
		return nil, err
	}
	insts, err := p.Assemble()
	if err != nil {
		return nil, err
	}
	info, err := arch.GetInfo("")
	if err != nil {
		return nil, err
	}
	socketNr, ok := info.SyscallNames["socket"]
	if !ok {
		return nil, errors.New("the architecture has no socket system call")
	}
	guard := []bpf.Instruction{
		bpf.LoadAbsolute{Off: 4, Size: 4}, // seccomp_data.arch
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: archID, SkipTrue: 1},
		bpf.RetConstant{Val: uint32(confineActionEPERM)},
		// As in the Docker profile, socket(AF_VSOCK, ...) fails: on a
		// virtual machine, vsock is the channel to the host. The kernel
		// reads only the low 32 bits of the family (an int), so the rule
		// reads only those bits (seccomp_data.args[0], little-endian on
		// amd64 and arm64).
		bpf.LoadAbsolute{Off: 0, Size: 4}, // seccomp_data.nr
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: uint32(socketNr), SkipFalse: 3},
		bpf.LoadAbsolute{Off: 16, Size: 4},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: unix.AF_VSOCK, SkipFalse: 1},
		bpf.RetConstant{Val: uint32(confineActionEPERM)},
	}
	raw, err := bpf.Assemble(append(guard, insts...))
	if err != nil {
		return nil, err
	}
	if len(raw) > unix.BPF_MAXINSNS {
		return nil, fmt.Errorf("the filter has %d instructions, more than %d", len(raw), unix.BPF_MAXINSNS)
	}
	return raw, nil
}

// loadConfineFilter loads the default filter on the calling thread only.
// The shim has CAP_SYS_ADMIN, so it does not set no_new_privs: a setuid
// program of the workload, for example fusermount3, still works.
func loadConfineFilter(keep uint64) error {
	raw, err := confineProgramBPF(keep)
	if err != nil {
		return err
	}
	filter := make([]unix.SockFilter, len(raw))
	for i, r := range raw {
		filter[i] = unix.SockFilter{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	_, _, e := unix.RawSyscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&prog)))
	runtime.KeepAlive(filter)
	if e != 0 {
		return e
	}
	return nil
}

// setConfineCaps removes from the bounding set of the calling thread each
// capability that keep does not have, and clears the ambient and the
// inheritable sets. The effective set of the shim does not change, so the
// shim can still set the user of the command.
func setConfineCaps(keep uint64) error {
	if keep != confineKeepAll {
		for c := 0; c < 64; c++ {
			if keep&(1<<c) != 0 {
				continue
			}
			if _, err := unix.PrctlRetInt(unix.PR_CAPBSET_READ, uintptr(c), 0, 0, 0); err != nil {
				if errors.Is(err, unix.EINVAL) {
					break // c is after the last capability of the kernel
				}
				return err
			}
			if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil {
				return err
			}
		}
	}
	err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0)
	if err != nil && !errors.Is(err, unix.EINVAL) {
		return err
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return err
	}
	data[0].Inheritable, data[1].Inheritable = 0, 0
	return unix.Capset(&hdr, &data[0])
}

// confineOwner is the guest agent that runs kit.start. The kit step
// "confine" records it, so that applyConfine can start the holder with
// the reaper of that guest agent.
type confineOwner struct {
	conf  *guestproto.KitConfine
	r     *reaper
	log   *logger
	stage string
}

// confineState is the confinement of this boot after applyConfine.
type confineState struct {
	owner   *confineOwner
	keep    uint64
	seccomp bool
	pidns   bool
	devices []string

	holder int
	mnt    *os.File
	pid    *os.File    // nil without a new PID namespace
	life   *os.File    // the holder stops when this pipe closes
	ready  atomic.Bool // the holder reported success
	dead   atomic.Bool
	exited chan struct{}
}

var (
	// confineMu makes applyConfine run one at a time.
	confineMu sync.Mutex
	// confinePending is the guest agent of the last kit step "confine".
	confinePending atomic.Pointer[confineOwner]
	// confineCur is the confinement of this boot, or nil.
	confineCur atomic.Pointer[confineState]
	// confineExe is the path of sandpit-init for the holder and the shim.
	confineExe = "/proc/self/exe"
)

func init() {
	if len(os.Args) > 0 && os.Args[0] == confineProgram {
		os.Exit(confineMain(os.Args[1:]))
	}
	registerFeature(guestproto.FeatureKitConfine)
	applyConfine = startConfine
	registerKitStep("confine", func(a *agent, kc *guestproto.KitConfig) error {
		confinePending.Store(&confineOwner{conf: &kc.Confine, r: a.reaper, log: a.log, stage: a.sys.path(guestproto.KitDir)})
		return nil
	})
}

// startConfine is applyConfine: it starts the holder and keeps the state
// for the processes of the workload.
func startConfine(c *guestproto.KitConfine) error {
	confineMu.Lock()
	defer confineMu.Unlock()
	own := confinePending.Load()
	if own == nil || own.conf != c {
		return errors.New("internal error: the confinement has no guest agent")
	}
	if st := confineCur.Load(); st != nil && st.owner.r == own.r && !st.dead.Load() {
		return nil // a kit.start that failed after the confinement started
	}
	keep, err := confineKeep(c.Caps)
	if err != nil {
		return err
	}
	st := &confineState{
		owner:   own,
		keep:    keep,
		seccomp: c.Seccomp != guestproto.KitSeccompOff,
		pidns:   c.PIDNS == guestproto.KitPIDNSChild,
		devices: slices.Clone(c.Devices),
		exited:  make(chan struct{}),
	}
	if err := st.startHolder(); err != nil {
		return err
	}
	confineCur.Store(st)
	seccompText := "default"
	if !st.seccomp {
		seccompText = "off"
	}
	pidText := "initial"
	if st.pidns {
		pidText = "child"
	}
	own.log.printf("kit start: the workload is confined: %d capabilities, seccomp %s, PID namespace %s, %d devices",
		st.capCount(), seccompText, pidText, len(st.devices))
	return nil
}

// capCount returns the number of capabilities that the workload keeps, or
// -1 for all.
func (st *confineState) capCount() int {
	if st.keep == confineKeepAll {
		return -1
	}
	return bits.OnesCount64(st.keep)
}

// startHolder starts the holder and opens its namespaces.
func (st *confineState) startHolder() (err error) {
	cfg := confineConfig{
		Role:       confineRoleHolder,
		PIDNS:      st.pidns,
		Privileged: !st.seccomp,
		Devices:    st.devices,
		Stage:      st.owner.stage,
	}
	if err := cfg.check(); err != nil {
		return err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	var closers []*os.File
	defer func() {
		for _, f := range closers {
			_ = f.Close()
		}
	}()
	lifeR, lifeW, err := os.Pipe()
	if err != nil {
		return err
	}
	closers = append(closers, lifeR)
	cfgR, cfgW, err := os.Pipe()
	if err != nil {
		_ = lifeW.Close()
		return err
	}
	closers = append(closers, cfgR, cfgW)
	repR, repW, err := os.Pipe()
	if err != nil {
		_ = lifeW.Close()
		return err
	}
	closers = append(closers, repR, repW)
	null, err := os.Open(os.DevNull)
	if err != nil {
		_ = lifeW.Close()
		return err
	}
	closers = append(closers, null)

	flags := uintptr(unix.CLONE_NEWNS)
	if st.pidns {
		flags |= unix.CLONE_NEWPID
	}
	attr := &syscall.ProcAttr{
		Dir:   "/",
		Env:   []string{},
		Files: []uintptr{lifeR.Fd(), null.Fd(), null.Fd(), cfgR.Fd(), repW.Fd()},
		Sys:   &syscall.SysProcAttr{Setsid: true, Cloneflags: flags},
	}
	pid, err := st.owner.r.forkExec(confineExe, []string{confineProgram, "3"}, attr, st.holderExit)
	if err != nil {
		_ = lifeW.Close()
		return fmt.Errorf("start the holder of the confinement: %w", err)
	}
	st.holder = pid
	_ = cfgR.Close()
	_ = repW.Close()
	closers = []*os.File{lifeR, null, repR}
	go func() {
		_, _ = cfgW.Write(data)
		_ = cfgW.Close()
	}()
	r, rerr := readConfineReport(repR)
	if rerr == nil {
		err = r.err(st.devices)
	} else {
		err = rerr
	}
	if err == nil {
		st.mnt, err = os.Open(fmt.Sprintf("/proc/%d/ns/mnt", pid))
	}
	if err == nil && st.pidns {
		st.pid, err = os.Open(fmt.Sprintf("/proc/%d/ns/pid", pid))
	}
	if err != nil {
		_ = lifeW.Close()
		_ = st.owner.r.signalPID(pid, syscall.SIGKILL)
		if st.mnt != nil {
			_ = st.mnt.Close()
		}
		return err
	}
	st.life = lifeW
	st.ready.Store(true)
	return nil
}

// holderExit runs when the holder stops. No new process of the workload
// can start after that.
func (st *confineState) holderExit(ws syscall.WaitStatus) {
	if !st.dead.Swap(true) {
		close(st.exited)
	}
	if st.ready.Load() {
		st.owner.log.printf("kit: the holder of the confinement stopped with the exit code %d; no new process of the workload can start", exitCode(ws))
	}
}

// stop stops the holder and closes the files of the state. Only the tests
// use it: in the guest, the holder runs until the guest agent stops.
func (st *confineState) stop() {
	if st.life != nil {
		_ = st.life.Close()
	}
	select {
	case <-st.exited:
	case <-time.After(10 * time.Second):
		_ = st.owner.r.signalPID(st.holder, syscall.SIGKILL)
		<-st.exited
	}
	if st.mnt != nil {
		_ = st.mnt.Close()
	}
	if st.pid != nil {
		_ = st.pid.Close()
	}
}

// confineHolder returns the PID of the holder of the workload, or 0.
func (r *reaper) confineHolder() int {
	st := confineCur.Load()
	if st == nil || st.owner.r != r || st.dead.Load() {
		return 0
	}
	return st.holder
}

var errConfineStopped = errors.New("the confinement of the workload stopped; restart the sandbox")

// forkExecWorkload starts a process of the workload: an exec session or
// the agent session. After applyConfine, the process starts in the
// confinement. Before, and without a kit, it is forkExec.
func (r *reaper) forkExecWorkload(path string, argv []string, attr *syscall.ProcAttr, onExit func(syscall.WaitStatus)) (int, error) {
	st := confineCur.Load()
	if st == nil || st.owner.r != r {
		return r.forkExec(path, argv, attr, onExit)
	}
	return st.forkExec(path, argv, attr, onExit)
}

// forkExecKit starts the process of a kit hook. After applyConfine (the
// startup and the background hooks), the process starts in the
// confinement.
func (a *agent) forkExecKit(path string, argv []string, attr *syscall.ProcAttr, onExit func(syscall.WaitStatus)) (pid int, err error) {
	err = a.gate.run(func() (err error) {
		pid, err = a.reaper.forkExecWorkload(path, argv, attr, onExit)
		return err
	})
	return pid, err
}

// forkExec starts the shim for one command and waits for its report. The
// PID is the PID of the shim. The shim is the leader of the session and
// of the process group, as the command would be without the shim.
func (st *confineState) forkExec(path string, argv []string, attr *syscall.ProcAttr, onExit func(syscall.WaitStatus)) (int, error) {
	if st.dead.Load() {
		return 0, errConfineStopped
	}
	if len(attr.Files) > maxConfineFiles {
		return 0, errors.New("the process has too many files")
	}
	cfg := confineConfig{
		Role:    confineRoleExec,
		PIDNS:   st.pidns,
		Path:    path,
		Dir:     attr.Dir,
		Files:   len(attr.Files),
		Keep:    st.keep,
		Seccomp: st.seccomp,
	}
	sys := &syscall.SysProcAttr{}
	if attr.Sys != nil {
		*sys = *attr.Sys
		if c := attr.Sys.Credential; c != nil {
			cfg.Cred = &confineCred{UID: c.Uid, GID: c.Gid, Groups: slices.Clone(c.Groups), NoSetGroups: c.NoSetGroups}
		}
		sys.Credential = nil
		// The shim is the session leader of a terminal, and the command
		// is its foreground process group. In a new PID namespace the
		// command cannot see the process group of the shim, so a shell
		// with job control must have its own process group.
		if attr.Sys.Setctty {
			cfg.Foreground, cfg.Ctty = true, attr.Sys.Ctty
		}
	}
	if err := cfg.check(); err != nil {
		return 0, err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return 0, err
	}
	cfgR, cfgW, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	repR, repW, err := os.Pipe()
	if err != nil {
		_ = cfgR.Close()
		_ = cfgW.Close()
		return 0, err
	}
	pidFD := ^uintptr(0) // closed in the shim
	if st.pid != nil {
		pidFD = st.pid.Fd()
	}
	base := len(attr.Files)
	files := append(slices.Clone(attr.Files), cfgR.Fd(), repW.Fd(), st.mnt.Fd(), pidFD)
	shimArgv := append([]string{confineProgram, strconv.Itoa(base)}, argv...)

	started := make(chan bool, 1)
	wrapped := func(ws syscall.WaitStatus) {
		if <-started && onExit != nil {
			onExit(ws)
		}
	}
	// The shim starts in "/": the working folder of the command is a path
	// of the mount namespace of the holder, which the shim joins before
	// it starts the command.
	pid, err := st.owner.r.forkExec(confineExe, shimArgv, &syscall.ProcAttr{Dir: "/", Env: attr.Env, Files: files, Sys: sys}, wrapped)
	_ = cfgR.Close()
	_ = repW.Close()
	if err != nil {
		_ = cfgW.Close()
		_ = repR.Close()
		return 0, err
	}
	go func() {
		_, _ = cfgW.Write(data)
		_ = cfgW.Close()
	}()
	rep, err := readConfineReport(repR)
	_ = repR.Close()
	if err == nil {
		err = rep.err(nil)
	} else {
		_ = st.owner.r.signalPID(pid, syscall.SIGKILL)
	}
	if err != nil {
		started <- false
		return 0, err
	}
	started <- true
	return pid, nil
}

// confineMain is the main function of the holder and of the shim. args
// are the arguments after the program name: the number of the first
// confinement file, then the argument list of the command (shim only).
func confineMain(args []string) int {
	runtime.LockOSThread() // the namespaces and the capabilities are per thread
	if len(args) < 1 {
		return confineFailExit
	}
	base, err := strconv.Atoi(args[0])
	if err != nil || base < 3 || base > maxConfineFiles {
		return confineFailExit
	}
	cfgFile := os.NewFile(uintptr(base), "config")
	report := os.NewFile(uintptr(base+1), "report")
	if cfgFile == nil || report == nil {
		return confineFailExit
	}
	data, err := io.ReadAll(io.LimitReader(cfgFile, maxConfineConfig+1))
	_ = cfgFile.Close()
	if err != nil {
		writeConfineReport(report, confineStageConfig, err, 0)
		return confineFailExit
	}
	cfg, err := decodeConfineConfig(data)
	if err != nil {
		writeConfineReport(report, confineStageConfig, syscall.EINVAL, 0)
		return confineFailExit
	}
	switch {
	case cfg.Role == confineRoleHolder && base == 3:
		return confineHolder(cfg, report)
	case cfg.Role == confineRoleExec && base == cfg.Files && len(args) > 1:
		return confineExec(cfg, base, args[1:], report)
	}
	writeConfineReport(report, confineStageConfig, syscall.EINVAL, 0)
	return confineFailExit
}

// confineHolder prepares the mount namespace, reports, and then waits
// until the guest agent closes the pipe on standard input, or until a
// SIGTERM (see below).
func confineHolder(cfg confineConfig, report *os.File) int {
	fail := func(stage uint32, err error, index int) int {
		writeConfineReport(report, stage, err, index)
		return confineFailExit
	}
	// Mounts of the guest after this point still come into the namespace,
	// but no mount of the workload goes out of it.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_SLAVE, ""); err != nil {
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			return fail(confineStagePropagation, err, 0)
		}
	}
	if cfg.PIDNS {
		if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
			return fail(confineStageProc, err, 0)
		}
	}
	if cfg.Privileged {
		for i, d := range cfg.Devices {
			if _, err := os.Stat(d); err != nil {
				return fail(confineStageDevice, err, i)
			}
		}
	} else {
		if stage, index, err := confineDev(cfg); err != nil {
			return fail(stage, err, index)
		}
		if err := confineMaskProc(); err != nil {
			return fail(confineStageMask, err, 0)
		}
		if err := confineReadOnlySys(); err != nil {
			return fail(confineStageSys, err, 0)
		}
	}
	writeConfineReport(report, confineStageOK, nil, 0)
	_ = report.Close()

	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGUSR1,
		syscall.SIGUSR2, syscall.SIGPIPE, syscall.SIGTSTP, syscall.SIGTTIN, syscall.SIGTTOU)
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGCHLD, syscall.SIGTERM)
	life := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(life)
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	stopping := false
	for {
		select {
		case <-life:
			return 0
		case s := <-sigs:
			if s != syscall.SIGTERM || stopping {
				break
			}
			// A shutdown of the guest agent sends SIGTERM to each
			// process. Without a PID namespace, the holder stops at once.
			// In its PID namespace, the holder stops when no other
			// process is left, because the stop of PID 1 kills them.
			if !cfg.PIDNS {
				return 0
			}
			stopping = true
			tick.Reset(confineStopPoll)
		case <-tick.C:
		}
		if !cfg.PIDNS {
			continue
		}
		confineReap()
		if stopping {
			if procs, err := listProcs("/proc"); err == nil && len(procs) == 0 {
				return 0
			}
		}
	}
}

// confineStopPoll is how often the holder looks for the processes of its
// PID namespace after a SIGTERM.
const confineStopPoll = 50 * time.Millisecond

// confineReap collects the exit status of each orphan process that ended.
// The holder is PID 1 of its PID namespace, so the orphans of the
// namespace are its children.
func confineReap() {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || pid <= 0 {
			return
		}
	}
}

// confineDevNodes are the device files of the small /dev. A device that
// the guest does not have is left out.
var confineDevNodes = []string{"null", "zero", "full", "random", "urandom", "tty"}

// confineDevDirs are the folders of the small /dev. They come from the
// guest with their mounts. A folder that the guest does not have is left
// out.
var confineDevDirs = []string{"pts", "shm", "mqueue"}

// confineDevLinks are the symbolic links of the small /dev. The devpts
// file systems of the guest have ptmxmode=0666, so pts/ptmx works for
// each user.
var confineDevLinks = [][2]string{
	{"ptmx", "pts/ptmx"},
	{"fd", "/proc/self/fd"},
	{"stdin", "/proc/self/fd/0"},
	{"stdout", "/proc/self/fd/1"},
	{"stderr", "/proc/self/fd/2"},
}

// confineDev makes the small /dev in a new folder in cfg.Stage, and moves
// it to /dev. It returns the stage that failed, the index of the device
// and the error.
func confineDev(cfg confineConfig) (uint32, int, error) {
	stage, err := os.MkdirTemp(cfg.Stage, ".dev-")
	if err != nil {
		return confineStageDev, 0, err
	}
	defer os.Remove(stage)
	if err := unix.Mount("tmpfs", stage, "tmpfs", unix.MS_NOSUID|unix.MS_NOEXEC, "mode=755,size=65536k"); err != nil {
		return confineStageDev, 0, err
	}
	moved := false
	defer func() {
		if !moved {
			_ = unix.Unmount(stage, unix.MNT_DETACH)
		}
	}()
	for _, n := range confineDevNodes {
		if err := confineBind("/dev/"+n, filepath.Join(stage, n), false); err != nil && !errors.Is(err, unix.ENOENT) {
			return confineStageDev, 0, err
		}
	}
	for _, n := range confineDevDirs {
		if err := confineBind("/dev/"+n, filepath.Join(stage, n), false); err != nil && !errors.Is(err, unix.ENOENT) {
			return confineStageDev, 0, err
		}
	}
	for _, l := range confineDevLinks {
		if err := os.Symlink(l[1], filepath.Join(stage, l[0])); err != nil {
			return confineStageDev, 0, err
		}
	}
	for i, d := range cfg.Devices {
		if err := confineBind(d, filepath.Join(stage, strings.TrimPrefix(d, "/dev/")), true); err != nil {
			return confineStageDevice, i, err
		}
	}
	if err := unix.Mount(stage, "/dev", "", unix.MS_MOVE, ""); err != nil {
		return confineStageDev, 0, err
	}
	moved = true
	return confineStageOK, 0, nil
}

// confineBind bind-mounts the file or the folder src on dst, and makes
// dst first. With parents, it also makes the parent folders of dst.
func confineBind(src, dst string, parents bool) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	if parents {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
	}
	if fi.IsDir() {
		if err := os.Mkdir(dst, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	} else {
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_ = f.Close()
	}
	return unix.Mount(src, dst, "", unix.MS_BIND|unix.MS_REC, "")
}

// confineMasked are the files and folders of /proc that the workload does
// not see. confineReadOnly are the paths of /proc that it cannot change.
// The lists are the lists of Docker. A path that the guest does not have
// is left out.
var (
	confineMasked = []string{
		"/proc/acpi", "/proc/kcore", "/proc/keys", "/proc/latency_stats", "/proc/timer_list",
		"/proc/timer_stats", "/proc/sched_debug", "/proc/scsi",
	}
	confineReadOnly = []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger"}
)

const confineROFlags = unix.MS_BIND | unix.MS_REMOUNT | unix.MS_RDONLY | unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC

// confineMaskProc hides and protects the paths of /proc.
func confineMaskProc() error {
	for _, p := range confineMasked {
		fi, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if fi.IsDir() {
			err = unix.Mount("tmpfs", p, "tmpfs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=0")
		} else {
			err = unix.Mount("/dev/null", p, "", unix.MS_BIND, "")
		}
		if err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
	}
	for _, p := range confineReadOnly {
		if err := confineRemountRO(p); err != nil {
			return err
		}
	}
	return nil
}

// confineReadOnlySys makes /sys and /sys/fs/cgroup read-only.
func confineReadOnlySys() error {
	for _, p := range []string{"/sys", "/sys/fs/cgroup"} {
		if err := confineRemountRO(p); err != nil {
			return err
		}
	}
	return nil
}

// confineRemountRO bind-mounts p on itself, with its sub-mounts, and
// makes the top mount read-only. A path that does not exist is left out.
func confineRemountRO(p string) error {
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := unix.Mount(p, p, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	return unix.Mount(p, p, "", confineROFlags, "")
}

// confineExec joins the namespaces of the holder, sets the capabilities
// and the seccomp filter, starts the command and waits for it. The files
// of the command are 0 to base-1. The files of the shim are base (the
// configuration), base+1 (the report), base+2 (the mount namespace) and
// base+3 (the PID namespace).
func confineExec(cfg confineConfig, base int, argv []string, report *os.File) int {
	fail := func(stage uint32, err error) int {
		writeConfineReport(report, stage, err, 0)
		return confineFailExit
	}
	mnt, pidns := base+2, base+3
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return fail(confineStageJoinFS, err)
	}
	if err := unix.Setns(mnt, unix.CLONE_NEWNS); err != nil {
		return fail(confineStageJoinMount, err)
	}
	if cfg.PIDNS {
		if err := unix.Setns(pidns, unix.CLONE_NEWPID); err != nil {
			return fail(confineStageJoinPID, err)
		}
	}
	_ = unix.Close(mnt)
	if cfg.PIDNS {
		// Without a PID namespace, the guest agent gives no file in this
		// place, and the Go runtime of the shim can use the number for its
		// own file.
		_ = unix.Close(pidns)
	}
	if err := setConfineCaps(cfg.Keep); err != nil {
		return fail(confineStageCaps, err)
	}
	if cfg.Seccomp {
		if err := loadConfineFilter(cfg.Keep); err != nil {
			return fail(confineStageSeccomp, err)
		}
	}
	syscall.CloseOnExec(int(report.Fd()))

	files := make([]uintptr, base)
	for i := range files {
		files[i] = uintptr(i)
	}
	sys := &syscall.SysProcAttr{}
	if c := cfg.Cred; c != nil {
		sys.Credential = &syscall.Credential{Uid: c.UID, Gid: c.GID, Groups: c.Groups, NoSetGroups: c.NoSetGroups}
	}
	if cfg.Foreground {
		// The file numbers of the shim and of the command are the same.
		sys.Foreground, sys.Ctty = true, cfg.Ctty
	}
	// Catch the signals before the start, so that none stops the shim.
	sigs := make(chan os.Signal, 16)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGUSR1,
		syscall.SIGUSR2, syscall.SIGPIPE, syscall.SIGTSTP, syscall.SIGTTIN, syscall.SIGTTOU, syscall.SIGALRM)
	pid, err := syscall.ForkExec(cfg.Path, argv, &syscall.ProcAttr{Dir: cfg.Dir, Env: syscall.Environ(), Files: files, Sys: sys})
	if err != nil {
		return fail(confineStageStart, err)
	}
	writeConfineReport(report, confineStageOK, nil, 0)
	_ = report.Close()
	go confineForward(sigs, pid)

	for {
		var ws syscall.WaitStatus
		got, err := syscall.Wait4(pid, &ws, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return confineFailExit
		}
		if got == pid && (ws.Exited() || ws.Signaled()) {
			return exitCode(ws)
		}
	}
}

// confineForward sends the termination signals that the shim gets to the
// command, but only when the command is not in the process group of the
// shim. A signal to the process group of the shim gets to the command
// directly. When the command leads its own process group (a command with
// a terminal), the signal goes to that process group, as a signal of the
// guest agent to a session does.
func confineForward(sigs <-chan os.Signal, pid int) {
	own := syscall.Getpgrp()
	for s := range sigs {
		sig, ok := s.(syscall.Signal)
		if !ok {
			continue
		}
		switch sig {
		case syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGUSR2:
		default:
			continue
		}
		pg, err := syscall.Getpgid(pid)
		switch {
		case err != nil || pg == own:
		case pg == pid:
			_ = syscall.Kill(-pid, sig)
		default:
			_ = syscall.Kill(pid, sig)
		}
	}
}
