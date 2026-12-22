//go:build !linux && !darwin && !windows

package service

import (
	"os/exec"
	"runtime"
)

// newPlatform returns the process Manager: Sandpit knows no per-user
// service manager on this system.
func newPlatform(o Options) (Manager, error) {
	return &processManager{
		o:      o,
		reason: "Sandpit has no per-user service for " + runtime.GOOS,
		spawn:  startCmd,
	}, nil
}

// detachAttempts returns one attempt that changes nothing.
func detachAttempts() []func(*exec.Cmd) { return []func(*exec.Cmd){func(*exec.Cmd) {}} }

// rootDir is the working folder of a daemon that Start runs.
func rootDir(string) string { return "/" }

// systemAccount is false on this system.
func systemAccount() bool { return false }
