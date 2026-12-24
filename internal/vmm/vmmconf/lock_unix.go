//go:build unix

package vmmconf

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// diskLockFile is the lock of the disks of a microVM in Config.DataDir.
const diskLockFile = "disk.lock"

// diskLockWait is the time that LockDisks waits for the end of an earlier
// helper. A killed process holds its locks until the system closes its
// files.
var diskLockWait = 3 * time.Second

// ErrDisksInUse tells that another helper holds the lock of LockDisks.
var ErrDisksInUse = errors.New("another virtual machine uses the disks of this sandbox")

// LockDisks takes the lock of the disks of a microVM in its data folder.
// Two virtual machines with the same read-write disk destroy its file
// system. The driver knows a running helper by helper.pid in the runtime
// folder, and that file can go: a system removes old files from a temporary
// folder, or the folders of a user at the last logout. Thus the helper
// takes this lock before it does anything else. The lock ends when the
// returned file closes or the process ends.
//
// The lock is on a file of its own, and not on a disk image, because the
// hypervisor can put its own locks on the images.
func LockDisks(dataDir string) (*os.File, error) {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(diskLockFile, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the disks: %w", err)
	}
	deadline := time.Now().Add(diskLockWait)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return f, nil
		case errors.Is(err, unix.EINTR):
			continue
		case !errors.Is(err, unix.EWOULDBLOCK):
			f.Close()
			return nil, fmt.Errorf("lock the disks: %w", err)
		case time.Now().After(deadline):
			f.Close()
			return nil, ErrDisksInUse
		}
		time.Sleep(50 * time.Millisecond)
	}
}
