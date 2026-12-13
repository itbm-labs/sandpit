//go:build !unix && !windows

package services

import (
	"os"
	"os/exec"
)

// setGroup does nothing on this system.
func setGroup(*exec.Cmd) {}

// interrupt stops p. This system has no SIGINT for another process, so the
// CLI cannot remove what it made.
func interrupt(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}
