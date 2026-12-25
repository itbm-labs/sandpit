package cli

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/term"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// resizeSignal stands for a change of the console size. Windows has no
// SIGWINCH, so notifySignals polls the console size (pollSize) and sends
// this value when the size changes.
type resizeSignal struct{}

func (resizeSignal) String() string { return "console resize" }
func (resizeSignal) Signal()        {}

// Windows sends syscall.SIGTERM to a console program when its console
// closes, when the user signs out and when Windows shuts down. Ctrl-C and
// Ctrl-Break give os.Interrupt.
var (
	sigTerm  os.Signal = syscall.SIGTERM
	sigWinch os.Signal = resizeSignal{}
)

func init() { pollSize = consoleSize }

// forwardSignals are the signals that exec sends to a command with no
// terminal (no -t): Ctrl-C as SIGINT, and the end of the console as
// SIGTERM.
var forwardSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

// endSignals end an attach to a TTY session (run, attach, exec -t). The
// CLI does not send them to the session.
var endSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

// sigHup is the signal of a console that closed: on Windows, SIGTERM.
// After it, the CLI writes nothing to the console.
var sigHup os.Signal = syscall.SIGTERM

// signalExit is the exit code of the CLI after a signal: 128 plus the
// signal number, as on Linux and macOS (130 for Ctrl-C).
func signalExit(s os.Signal) int {
	if sig, ok := s.(syscall.Signal); ok {
		return 128 + int(sig)
	}
	return exitFailed
}

// signalNames are the guest names of the signals that Windows gives to a
// console program.
var signalNames = map[syscall.Signal]string{
	syscall.SIGINT:  "SIGINT",
	syscall.SIGTERM: "SIGTERM",
}

func signalName(s os.Signal) string {
	if sig, ok := s.(syscall.Signal); ok {
		if n, ok := signalNames[sig]; ok {
			return n
		}
	}
	return s.String()
}

// detach makes the daemon process leave the console of the CLI: it gets no
// console (DETACHED_PROCESS) and its own process group, so Ctrl-C in the
// console does not stop it. When the CLI runs in a job object that allows
// it, the daemon also leaves the job (CREATE_BREAKAWAY_FROM_JOB): a
// terminal can end its job, and all processes in it, when it closes. A job
// that does not allow this would make the start fail, so then the daemon
// stays in the job.
func detach(cmd *exec.Cmd) {
	flags := uint32(windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP)
	if mayBreakAway() {
		flags |= windows.CREATE_BREAKAWAY_FROM_JOB
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags, HideWindow: true}
}

var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// mayBreakAway tells if this process is in a job object that lets a child
// process leave it (JOB_OBJECT_LIMIT_BREAKAWAY_OK). A process in no job
// needs no flag, and a job with JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK lets
// each child leave with no flag.
func mayBreakAway() bool {
	var in int32
	if r, _, _ := procIsProcessInJob.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&in))); r == 0 || in == 0 {
		return false
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	// Job handle 0 is the job of this process.
	if err := windows.QueryInformationJobObject(0, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return false
	}
	return info.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK != 0
}

// processAlive tells if a process with this ID runs.
func processAlive(pid int) bool { return winsec.ProcessAlive(pid) }

// terminate ends the daemon process pid. "sandpit daemon stop" asks the
// daemon to stop over the API first; terminate is the last step, for a
// daemon that does not answer. Windows has no SIGTERM for a process with
// no console, so terminate uses TerminateProcess. It ends only a process
// whose program is sandpitd.exe, because Windows soon gives the ID of an
// ended process to a new process. The sandboxes keep running: their
// helpers are not in the job of the daemon.
func terminate(pid int) error { return winsec.TerminateProgram(pid, "sandpitd") }

// kill ends a process that does not act on terminate. On Windows,
// terminate already ends the process.
func kill(pid int) error { return terminate(pid) }

// openShared opens a log file for reading. Another program can rename or
// remove the file while it is open (winsec.OpenShared).
func openShared(name string) (*os.File, error) { return winsec.OpenShared(name) }

// ownedByRoot tells if root owns the file. Windows has no set-user-ID
// programs, so the doctor check of such a program does not apply.
func ownedByRoot(os.FileInfo) bool { return false }

// consoleSize returns the size of the console of stdout, else of stderr.
// The input handle of a console has no size.
func consoleSize() (int, int, error) {
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if fd := int(f.Fd()); term.IsTerminal(fd) {
			return term.GetSize(fd)
		}
	}
	return 0, 0, errNoTerminal
}
