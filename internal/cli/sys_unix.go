//go:build unix

package cli

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	sigTerm  os.Signal = syscall.SIGTERM
	sigWinch os.Signal = syscall.SIGWINCH
)

// forwardSignals are the signals that exec sends to a command with no
// terminal (no -t).
var forwardSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2}

// endSignals end an attach to a TTY session (run, attach, exec -t). The CLI
// does not send them to the session: the session keeps running, for
// example when the terminal closes (SIGHUP).
var endSignals = []os.Signal{syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT}

// sigHup is the signal of a terminal that closed.
var sigHup os.Signal = syscall.SIGHUP

// signalExit is the exit code of the CLI after a signal: 128 plus the
// signal number, as in a shell.
func signalExit(s os.Signal) int {
	if sig, ok := s.(syscall.Signal); ok {
		return 128 + int(sig)
	}
	return exitFailed
}

func signalName(s os.Signal) string {
	if sig, ok := s.(syscall.Signal); ok {
		if n := unix.SignalName(sig); n != "" {
			return n
		}
	}
	return s.String()
}

// detach makes a child process leave the session of the CLI.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// processAlive tells if a process with this ID runs.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

// kill ends a process that does not act on terminate.
func kill(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }

// ownedByRoot tells if root owns the file.
func ownedByRoot(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0
}

// openShared opens a log file for reading. An open file does not block a
// rename or a remove on this system.
func openShared(name string) (*os.File, error) { return os.Open(name) }
