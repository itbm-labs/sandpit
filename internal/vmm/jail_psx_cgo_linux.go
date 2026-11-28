//go:build cgo

package vmm

import (
	"fmt"
	"os"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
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

// psxTaskDir is the folder that libpsx lists.
func psxTaskDir() string {
	return fmt.Sprintf("/proc/%d/task", os.Getpid())
}
