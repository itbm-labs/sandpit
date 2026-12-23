//go:build unix

package credhelper

import (
	"os/exec"
	"syscall"
)

// setProcess puts the helper in its own process group, and makes a
// cancel of the call stop the whole group. So a program that the helper
// starts (for example the CLI of a secret manager) stops too. A helper in
// its own group also cannot read from the terminal of the daemon.
func setProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return cmd.Process.Kill()
	}
}
