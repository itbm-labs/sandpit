//go:build unix

package vmmconf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// lockWait is the time that LockData waits for the end of an earlier
// helper. A killed process holds its locks until the system closes its
// files.
var lockWait = 3 * time.Second

// lockPoll is the time between two tries of a lock.
const lockPoll = 50 * time.Millisecond

// flock is flock(2). Tests replace it.
var flock = unix.Flock

// DataLock is the lock of a running helper (LockData).
type DataLock struct {
	// Unsupported tells why the file system of the data folder has no
	// locks, for example NFS with no lock service. It is nil when this
	// process holds the lock.
	Unsupported error

	f *os.File
}

// LockData takes the lock of the data folder of a sandbox (LockFile), and
// writes the PID of this process in it. Two helpers with the same disk or
// the same upper layer destroy the files of the sandbox. The driver finds a
// running helper with helper.pid in the runtime folder, and that file can
// go while the helper runs: a system removes old files from a temporary
// folder, or the runtime folder of a user at the last logout. Thus the
// helper takes this lock before it does anything else, and the driver
// reads the PID from the lock when helper.pid is missing. The lock ends
// when the process ends.
//
// LockData waits a short time for the end of an earlier helper. Then it
// returns a *LockedError. A file system with no locks is not an error: the
// sandbox then runs with no lock, and DataLock.Unsupported tells it.
//
// The lock is on a file of its own, and not on a disk image, because the
// hypervisor can put its own locks on the images.
func LockData(dataDir string) (*DataLock, error) {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(LockFile, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the sandbox: %w", err)
	}
	l := &DataLock{f: f}
	if err := waitLock(context.Background(), f, unix.LOCK_EX, lockWait); err != nil {
		if !noLocks(err) {
			f.Close()
			return nil, err
		}
		l.Unsupported = err
	}
	// The lock works with no PID in it, so an error of the write, for
	// example on a full disk, does not stop the helper.
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return l, nil
}

// Clear removes the PID from the lock file. A helper that ends by itself
// calls it before it removes helper.pid. Thus the driver can tell the end
// of the helper from the loss of the runtime folder, also while the
// process still needs time to end. The lock stays.
func (l *DataLock) Clear() {
	if l == nil {
		return
	}
	// First overwrite the PID: a jail can refuse to cut a file that the
	// process opened before the jail.
	if fi, err := l.f.Stat(); err == nil && fi.Size() <= maxLockBytes {
		_, _ = l.f.WriteAt(bytes.Repeat([]byte("\n"), int(fi.Size())), 0)
	}
	_ = l.f.Truncate(0)
}

// Close drops the lock.
func (l *DataLock) Close() error {
	if l == nil {
		return nil
	}
	return l.f.Close()
}

// maxLockBytes is the largest lock file that WaitUnlocked and Clear use.
const maxLockBytes = 32

// WaitUnlocked waits until no helper holds the lock of the data folder
// dataDir (LockData), for at most wait. It returns a *LockedError when a
// process still holds the lock then. The driver calls it before it changes
// or removes the files of a sandbox. A folder with no lock file, and a
// file system with no locks, have no lock.
func WaitUnlocked(ctx context.Context, dataDir string, wait time.Duration) error {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil
	}
	defer root.Close()
	f, err := root.OpenFile(LockFile, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	// A shared lock: two checks at the same time do not see each other. A
	// helper that starts now waits longer than this lock stays.
	err = waitLock(ctx, f, unix.LOCK_SH, wait)
	var locked *LockedError
	if errors.As(err, &locked) || ctx.Err() != nil && err != nil {
		return err
	}
	return nil
}

// waitLock takes a lock on f. It waits up to wait, and then returns a
// *LockedError.
func waitLock(ctx context.Context, f *os.File, how int, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := flock(int(f.Fd()), how|unix.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, unix.EINTR):
			continue
		case !errors.Is(err, unix.EWOULDBLOCK):
			return fmt.Errorf("lock the sandbox: %w", err)
		case !time.Now().Before(deadline):
			return &LockedError{PID: lockPID(f)}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// lockPID reads the PID in the lock file f, or 0.
func lockPID(f *os.File) int {
	b := make([]byte, maxLockBytes)
	n, _ := f.ReadAt(b, 0)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	if err != nil || pid <= 1 {
		return 0
	}
	return pid
}

// noLocks tells if err is the error of a file system that has no locks.
func noLocks(err error) bool {
	for _, e := range []error{unix.ENOLCK, unix.ENOTSUP, unix.EOPNOTSUPP, unix.ENOSYS} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}
