//go:build unix

package sshagent

import (
	"os/exec"
	"syscall"
	"testing"
)

// mkfifo makes a named pipe (FIFO) at path.
func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

// runAs makes cmd run as the user uid and the group gid.
func runAs(t *testing.T, cmd *exec.Cmd, uid, gid int) {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
}
