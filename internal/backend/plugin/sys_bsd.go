//go:build unix && !linux

package plugin

import "syscall"

// maxSocketPath is the largest length in bytes of a Unix socket path:
// sun_path has 104 bytes with the closing zero byte.
const maxSocketPath = 103

// lockStartThread is false: only Linux has the parent-death signal.
const lockStartThread = false

// sysProcAttr puts the plug-in in its own process group, so that a signal
// to the group of the daemon does not reach it.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
