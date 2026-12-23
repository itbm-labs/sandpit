//go:build linux && !amd64 && !arm64

package agent

import (
	"errors"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// This guest agent has no seccomp tables for its architecture, so it
// cannot confine the workload (confine_linux.go). It does not register
// guestproto.FeatureKitConfine, so the daemon refuses a kit sandbox that
// needs a confinement. If kit.start still gets one, it fails: the
// workload never runs with less confinement than the kits ask for.

func init() {
	applyConfine = func(*guestproto.KitConfine) error {
		return errors.New("this guest cannot confine the workload")
	}
}

// forkExecWorkload starts a process of the workload.
func (r *reaper) forkExecWorkload(path string, argv []string, attr *syscall.ProcAttr, onExit func(syscall.WaitStatus)) (int, error) {
	return r.forkExec(path, argv, attr, onExit)
}

// forkExecKit starts the process of a kit hook.
func (a *agent) forkExecKit(path string, argv []string, attr *syscall.ProcAttr, onExit func(syscall.WaitStatus)) (int, error) {
	return a.reaper.forkExec(path, argv, attr, onExit)
}
