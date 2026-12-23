package sandbox

import (
	"errors"
	"syscall"
)

// The Windows errors for a disk with no free space.
const (
	windowsHandleDiskFull syscall.Errno = 39  // ERROR_HANDLE_DISK_FULL
	windowsDiskFull       syscall.Errno = 112 // ERROR_DISK_FULL
)

// isDiskFull tells if err is the error of a disk with no free space.
// Windows does not give ENOSPC: it has its own error numbers.
func isDiskFull(err error) bool { return isDiskFullOn(hostOS, err) }

// isDiskFullOn is isDiskFull for the system goos. The Windows numbers are
// other errors on the other systems.
func isDiskFullOn(goos string, err error) bool {
	if errors.Is(err, syscall.ENOSPC) {
		return true
	}
	return goos == "windows" && (errors.Is(err, windowsDiskFull) || errors.Is(err, windowsHandleDiskFull))
}
