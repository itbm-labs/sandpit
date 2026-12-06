package service

import (
	"os/exec"
	"syscall"
)

// newPlatform returns the systemd Manager, or the process Manager when the
// user has no systemd user manager.
func newPlatform(o Options) (Manager, error) { return newSystemd(o), nil }

// detachAttempts returns the ways to start sandpitd away from the caller,
// in order: a new session, so that the daemon does not get the SIGHUP of
// a terminal that closes.
func detachAttempts() []func(*exec.Cmd) {
	return []func(*exec.Cmd){func(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }}
}

// rootDir is the working folder of a daemon that Start runs.
func rootDir(string) string { return "/" }

// systemAccount is false: Linux has no Windows service accounts.
func systemAccount() bool { return false }
