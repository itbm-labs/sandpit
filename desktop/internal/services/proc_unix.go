//go:build unix

package services

import (
	"os"
	"os/exec"
	"syscall"
)

// setGroup starts the command in a new process group, so that interrupt
// reaches the CLI and the programs that it starts.
func setGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// interrupt sends SIGINT to the process group of p.
func interrupt(p *os.Process) error {
	if p == nil {
		return nil
	}
	if err := syscall.Kill(-p.Pid, syscall.SIGINT); err != nil {
		return p.Signal(os.Interrupt)
	}
	return nil
}
