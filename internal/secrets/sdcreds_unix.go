//go:build unix

package secrets

import (
	"os/exec"
	"syscall"
)

// setNoTTY starts the command in a new session with no controlling
// terminal, so that it cannot ask for a password.
func setNoTTY(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
