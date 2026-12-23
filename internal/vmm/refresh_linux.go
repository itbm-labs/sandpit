package vmm

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// The refresh of the review overlay.
//
// The kernel keeps each name that it looked up in an overlay, and also each
// name that it did not find, with no time limit. A host program can replace
// a file in the workspace, which is the lower layer. The overlay then still
// shows the old file. A new host file stays hidden when the sandbox looked
// for its name before. A reconfiguration of the overlay (a remount with no
// new option) makes the kernel drop each name that no program uses. It
// changes no file, no option and no mount flag. Open files, whiteouts and
// the changes in the upper layer stay as they are.
//
// After its jail, the helper cannot do this: Landlock refuses each remount,
// also with all capabilities. So before the jail, the helper starts one
// small process, the refresher ("sandpit-vmm review-refresh"). The helper
// opens a configuration context of the overlay with fspick, and gives it to
// the refresher on file descriptor 3. The refresher then drops all
// capabilities but CAP_SYS_ADMIN, which the kernel wants for a
// reconfiguration. Its seccomp filter allows only the system calls of the
// Go runtime, read, write, and fsconfig with FSCONFIG_CMD_RECONFIGURE on
// file descriptor 3. It cannot open a file, make a socket or a process, or
// set an option of the overlay.
//
// The helper writes one byte for each refresh on file descriptor 4. The
// refresher does the refresh and writes one byte on file descriptor 5: 0,
// or the error number. It writes the first byte when its jail is ready. It
// stops when the helper closes its end or dies.
//
// runsc also keeps names. A name that runsc keeps is in use for the kernel,
// so the refresh does not drop it. Thus the mount of the merged view has the
// option dcache=0 (see buildMounts): runsc keeps no name that no guest
// program uses.

const (
	refreshContextFD = 3
	refreshRequestFD = 4
	refreshAnswerFD  = 5

	// refreshStartTimeout limits the time of the start of the refresher.
	refreshStartTimeout = 20 * time.Second
)

// refreshSyscalls are the system calls of the Go runtime and of the loop of
// the refresher. The other calls fail with EPERM. The list holds names for
// all architectures.
var refreshSyscalls = []string{
	"read", "write", "close", "exit", "exit_group",
	"futex", "nanosleep", "clock_nanosleep", "clock_gettime", "gettimeofday", "sched_yield",
	"mmap", "munmap", "madvise", "mprotect", "brk",
	"rt_sigaction", "rt_sigprocmask", "rt_sigreturn", "sigaltstack", "restart_syscall",
	"getpid", "gettid", "set_robust_list", "rseq", "sched_getaffinity",
	"epoll_wait", "epoll_pwait",
}

// refreshSeccompPolicy returns the seccomp policy of the refresher process
// pid, and the audit architecture of the native system calls.
func refreshSeccompPolicy(pid int) (seccomp.Policy, uint32, error) {
	info, err := arch.GetInfo("")
	if err != nil {
		return seccomp.Policy{}, 0, fmt.Errorf("seccomp: %w", err)
	}
	var names []string
	for _, n := range refreshSyscalls {
		if _, ok := info.SyscallNames[n]; ok {
			names = append(names, n)
		}
	}
	conds := []seccomp.NameWithConditions{
		{Name: "fsconfig", Conditions: []seccomp.Condition{
			{Argument: 0, Operation: seccomp.Equal, Value: refreshContextFD},
			{Argument: 1, Operation: seccomp.Equal, Value: unix.FSCONFIG_CMD_RECONFIGURE},
		}},
		// The Go runtime signals its own threads.
		{Name: "tgkill", Conditions: []seccomp.Condition{{Argument: 0, Operation: seccomp.Equal, Value: uint64(pid)}}},
	}
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		// The flags are the first argument (see seccompPolicy). Only a new
		// thread is allowed, not a new process or namespace.
		conds = append(conds, seccomp.NameWithConditions{Name: "clone", Conditions: []seccomp.Condition{
			{Argument: 0, Operation: seccomp.BitsSet, Value: unix.CLONE_THREAD},
			{Argument: 0, Operation: seccomp.BitsNotSet, Value: cloneNamespaceFlags},
		}})
	}
	groups := []seccomp.SyscallGroup{{Action: seccomp.ActionAllow, Names: names, NamesWithCondtions: conds}}
	if _, ok := info.SyscallNames["clone3"]; ok {
		groups = append(groups, seccomp.SyscallGroup{Action: actionENOSYS, Names: []string{"clone3"}})
	}
	return seccomp.Policy{DefaultAction: seccomp.ActionErrno, Syscalls: groups}, uint32(info.ID), nil
}

// applyRefreshJail restricts all threads of the refresher.
func applyRefreshJail() error {
	if err := dropCapabilitiesExcept(1 << unix.CAP_SYS_ADMIN); err != nil {
		return fmt.Errorf("drop capabilities: %w", err)
	}
	p, archID, err := refreshSeccompPolicy(os.Getpid())
	if err != nil {
		return err
	}
	if err := loadSeccomp(p, archID); err != nil {
		return fmt.Errorf("seccomp: %w", err)
	}
	return nil
}

// runReviewRefresh is the command "review-refresh": the refresher process.
func runReviewRefresh(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm review-refresh")
		return 2
	}
	if err := applyRefreshJail(); err != nil {
		return fail(err)
	}
	var b [1]byte
	for {
		// The first answer tells that the jail is ready.
		if _, err := unix.Write(refreshAnswerFD, b[:]); err != nil {
			return 0
		}
		n, err := readRetry(refreshRequestFD, b[:])
		if err != nil || n == 0 {
			return 0 // The helper stopped.
		}
		b[0] = refreshAnswer(unix.FsconfigReconfigure(refreshContextFD))
	}
}

// readRetry is unix.Read, and starts again after a signal.
func readRetry(fd int, b []byte) (int, error) {
	for {
		n, err := unix.Read(fd, b)
		if !errors.Is(err, unix.EINTR) {
			return n, err
		}
	}
}

// refreshAnswer returns the answer byte for the result of a refresh.
func refreshAnswer(err error) byte {
	if err == nil {
		return 0
	}
	var e syscall.Errno
	if errors.As(err, &e) && e > 0 && e < 256 {
		return byte(e)
	}
	return byte(unix.EIO)
}

// reviewRefresher is the helper side of the refresher process.
type reviewRefresher struct {
	cmd *exec.Cmd

	// mu serialises the refreshes. err is the error that ended the use of
	// the refresher: after it, the two sides can be out of step, or the
	// kernel refuses the context.
	mu       sync.Mutex
	err      error
	req, ans *os.File
}

// startReviewRefresher starts the refresher for the overlay at target. The
// helper calls it before its jail.
func startReviewRefresher(target string) (*reviewRefresher, error) {
	fd, err := unix.Fspick(unix.AT_FDCWD, target, unix.FSPICK_CLOEXEC|unix.FSPICK_SYMLINK_NOFOLLOW)
	if err != nil {
		return nil, fmt.Errorf("fspick: %w", err)
	}
	fsctx := os.NewFile(uintptr(fd), "fscontext")
	defer fsctx.Close()
	reqR, reqW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer reqR.Close()
	ansR, ansW, err := os.Pipe()
	if err != nil {
		reqW.Close()
		return nil, err
	}
	defer ansW.Close()
	cmd := exec.Command("/proc/self/exe", refreshCommand)
	cmd.Env = runscEnv
	cmd.Dir = "/"
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{fsctx, reqR, ansW} // File descriptors 3, 4 and 5.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		reqW.Close()
		ansR.Close()
		return nil, err
	}
	r := &reviewRefresher{cmd: cmd, req: reqW, ans: ansR}
	// The other ends in this process must close first, so that the read
	// ends when the refresher stops.
	ansW.Close()
	if err := r.answer(refreshStartTimeout); err != nil {
		r.close()
		return nil, fmt.Errorf("the refresher did not start: %w", err)
	}
	return r, nil
}

// answer reads one answer of the refresher.
func (r *reviewRefresher) answer(timeout time.Duration) error {
	if err := r.ans.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	var b [1]byte
	if _, err := r.ans.Read(b[:]); err != nil {
		return err
	}
	if b[0] != 0 {
		return syscall.Errno(b[0])
	}
	return nil
}

// refresh makes the kernel drop the names of the overlay that no program
// uses. After an error, each later call gives the same error.
func (r *reviewRefresher) refresh() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	_, err := r.req.Write([]byte{1})
	if err == nil {
		err = r.answer(helperproto.ReviewRefreshTimeout)
	}
	if err != nil {
		r.err = fmt.Errorf("refresh the review overlay: %w", err)
	}
	return r.err
}

// close stops the refresher and waits for its end. The refresher holds the
// overlay, so it must not outlive the helper.
func (r *reviewRefresher) close() {
	// Close the pipes before the lock: this ends a refresh that waits, so
	// that a slow refresh does not hold up the stop of the sandbox.
	r.req.Close()
	r.ans.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == nil {
		r.err = errors.New("the helper stops")
	}
	done := make(chan struct{})
	go func() {
		_ = r.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(killWait):
	}
}
