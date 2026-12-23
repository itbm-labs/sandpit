package plugin

import "syscall"

// maxSocketPath is the largest length in bytes of a Unix socket path:
// sun_path has 108 bytes with the closing zero byte.
const maxSocketPath = 107

// lockStartThread tells the start goroutine to keep its thread, because
// the parent-death signal belongs to the thread that starts the process.
const lockStartThread = true

// sysProcAttr puts the plug-in in its own process group, so that a signal
// to the group of the daemon does not reach it. The plug-in gets SIGKILL
// when the daemon ends without a stop of the plug-in. The helpers of the
// plug-in do not get this signal.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
