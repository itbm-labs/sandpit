// Package diskspace tells how much free space a file system of the host
// has, and if an error comes from a file system with no free space.
package diskspace

import (
	"errors"
	"runtime"
	"syscall"
)

// The Windows errors for a disk with no free space.
const (
	WindowsHandleDiskFull syscall.Errno = 39  // ERROR_HANDLE_DISK_FULL
	WindowsDiskFull       syscall.Errno = 112 // ERROR_DISK_FULL
)

// Message and Hint are the text for the user when a write fails because
// the file system of the Sandpit folders is full. The commands of the hint
// work with a full disk.
const (
	Message = "the disk of the host is full"
	Hint    = "Free some disk space, then try again. To see what Sandpit uses, run: sandpit df. To remove a sandbox with its disk, run: sandpit rm NAME. To remove a template, run: sandpit template rm REF"
)

const (
	// LowBytes is the free space below which sandpit doctor gives a
	// warning. A template with its root file system uses some GiB, and a
	// sandbox writes its packages and Docker images to the same disk.
	LowBytes = 10 << 30
	// FullBytes is the free space below which the disk of the data folder
	// counts as full: the writes of the daemon fail, or will soon fail.
	FullBytes = 64 << 20
	// SmallFullBytes is FullBytes for the config, the state and the runtime
	// folder. They have only small files, and the runtime folder is often
	// a small file system in the memory.
	SmallFullBytes = 1 << 20
)

// IsFull tells if err is the error of a file system with no free space, or
// of a user who used all the disk quota.
func IsFull(err error) bool { return IsFullOn(runtime.GOOS, err) }

// IsFullOn is IsFull for the system goos. Windows does not give ENOSPC: it
// has its own error numbers, which are other errors on the other systems.
func IsFullOn(goos string, err error) bool {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return true
	}
	return goos == "windows" && (errors.Is(err, WindowsDiskFull) || errors.Is(err, WindowsHandleDiskFull))
}
