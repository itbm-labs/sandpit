//go:build unix

package vmmconf

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// lockWait is the time that LockData waits for the end of an earlier
// helper. A killed process holds its locks until the system closes its
// files.
var lockWait = 3 * time.Second

// ErrLocked tells that another helper holds the lock of LockData.
var ErrLocked = errors.New("another helper of this sandbox still runs")

// LockData takes the lock of the data folder of a sandbox (LockFile), and
// writes the PID of this process in it. Two helpers with the same disk or
// the same upper layer destroy the files of the sandbox. The driver finds a
// running helper with helper.pid in the runtime folder, and that file can
// go while the helper runs: a system removes old files from a temporary
// folder, or the runtime folder of a user at the last logout. Thus the
// helper takes this lock before it does anything else, and the driver
// reads the PID from the lock when helper.pid is missing. The lock ends
// when the returned file closes or the process ends.
//
// The lock is on a file of its own, and not on a disk image, because the
// hypervisor can put its own locks on the images.
func LockData(dataDir string) (*os.File, error) {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(LockFile, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the sandbox: %w", err)
	}
	if err := flock(f); err != nil {
		f.Close()
		return nil, err
	}
	// The lock works with no PID in it, so an error of the write, for
	// example on a full disk, does not stop the helper.
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return f, nil
}

// flock takes an exclusive lock on f. It waits up to lockWait.
func flock(f *os.File) error {
	deadline := time.Now().Add(lockWait)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, unix.EINTR):
			continue
		case !errors.Is(err, unix.EWOULDBLOCK):
			return fmt.Errorf("lock the sandbox: %w", err)
		case time.Now().After(deadline):
			return ErrLocked
		}
		time.Sleep(50 * time.Millisecond)
	}
}
