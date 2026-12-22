//go:build unix

package opener

import (
	"os/exec"
	"syscall"
)

// detach starts the program in a new session.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
