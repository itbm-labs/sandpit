//go:build cgo

package vmm

import (
	"fmt"
	"os"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

// psxRules returns the Landlock rules that the psx package needs after the
// restriction. With cgo, psx uses libpsx, which lists /proc/PID/task at each
// system call for all threads, and stops the process with SIGKILL when it
// cannot. dropCapabilities makes such calls after Landlock. go-landlock adds
// this rule itself only when the kernel has no Landlock TSYNC (ABI 7 and
// earlier). make build and the release builds of sandpit-vmm use cgo, so
// they use this rule. A build without cgo uses syscall.AllThreadsSyscall
// and needs no rule.
func psxRules() []landlock.Rule {
	return []landlock.Rule{landlock.PathAccess(psxAccess, psxTaskDir())}
}

// psxAccess is the access right that libpsx needs in psxTaskDir.
const psxAccess = llsys.AccessFSReadDir

// holdPsxTaskDir keeps psxTaskDir open until the caller calls release. Call
// it before the Landlock restriction, and release after the last psx call.
//
// The rule of psxRules is for the inode of the folder. procfs makes a new
// inode at the next lookup when the kernel dropped the folder from its
// cache, which it does when it needs memory. The rule does not hold for the
// new inode, so libpsx cannot list the folder and stops the helper: the
// sandbox does not start. An open descriptor keeps the folder in the cache.
func holdPsxTaskDir() (release func()) {
	fd, err := unix.Open(psxTaskDir(), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return func() {}
	}
	return func() { _ = unix.Close(fd) }
}

// psxTaskDir is the folder that libpsx lists.
func psxTaskDir() string {
	return fmt.Sprintf("/proc/%d/task", os.Getpid())
}
