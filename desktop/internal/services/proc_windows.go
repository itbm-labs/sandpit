//go:build windows

package services

import (
	"os"
	"os/exec"
	"syscall"
)

// createNoWindow is the CREATE_NO_WINDOW flag of CreateProcess.
const createNoWindow = 0x08000000

// setGroup starts the CLI in a new process group with no console window.
// The app has no console, so Windows would otherwise open a new console
// window for each run of the CLI. The output still goes to the pipes of
// the app.
func setGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow}
}

// interrupt stops p. The CLI has no console that can get a Ctrl-Break from
// the app, so the CLI cannot remove what it made, for example the builder
// sandbox of a template build.
func interrupt(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}
