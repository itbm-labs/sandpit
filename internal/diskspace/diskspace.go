// Package diskspace tells how much free disk space a folder has, and finds
// the errors of a full disk.
package diskspace

import (
	"errors"
	"syscall"
)

// The Windows errors for a disk with no free space.
const (
	windowsHandleDiskFull syscall.Errno = 39  // ERROR_HANDLE_DISK_FULL
	windowsDiskFull       syscall.Errno = 112 // ERROR_DISK_FULL
)

// IsFull tells if err is the error of a disk with no free space on the
// system goos (runtime.GOOS), or of a user who has no disk quota left.
// Windows does not give ENOSPC: it has its own error numbers, which are
// other errors on the other systems.
func IsFull(goos string, err error) bool {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return true
	}
	return goos == "windows" && (errors.Is(err, windowsDiskFull) || errors.Is(err, windowsHandleDiskFull))
}
