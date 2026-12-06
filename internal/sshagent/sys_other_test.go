//go:build !unix

package sshagent

import (
	"os/exec"
	"testing"
)

// mkfifo skips the test: this system has no named pipes in the file
// system.
func mkfifo(t *testing.T, _ string) {
	t.Helper()
	t.Skip("this system has no named pipes (FIFOs) in the file system")
}

// runAs skips the test: this system has no Unix user IDs.
func runAs(t *testing.T, _ *exec.Cmd, _, _ int) {
	t.Helper()
	t.Skip("this system has no Unix user IDs")
}
