//go:build unix

package vmmconf

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLockData(t *testing.T) {
	old := lockWait
	t.Cleanup(func() { lockWait = old })
	lockWait = 0
	dir := t.TempDir()
	first, err := LockData(dir)
	if err != nil {
		t.Fatal(err)
	}
	var locked *LockedError
	if _, err := LockData(dir); !errors.Is(err, ErrLocked) || !errors.As(err, &locked) || locked.PID != os.Getpid() {
		t.Fatalf("a second lock: %v", err)
	}
	if !strings.Contains(locked.Error(), strconv.Itoa(os.Getpid())) || !strings.Contains(locked.Hint(), "kill "+strconv.Itoa(os.Getpid())) {
		t.Errorf("error %q, hint %q", locked, locked.Hint())
	}
	pid := strconv.Itoa(os.Getpid()) + "\n"
	if data, err := os.ReadFile(filepath.Join(dir, LockFile)); err != nil || string(data) != pid {
		t.Errorf("the lock has %q, %v; want %q", data, err, pid)
	}
	// Another sandbox has its own lock.
	other, err := LockData(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other.Close()

	// The second helper waits until the first one ends.
	lockWait = 10 * time.Second
	go func() {
		time.Sleep(100 * time.Millisecond)
		first.Close()
	}()
	second, err := LockData(dir)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

func TestLockDataLink(t *testing.T) {
	dir, target := t.TempDir(), filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, LockFile)); err != nil {
		t.Fatal(err)
	}
	if f, err := LockData(dir); err == nil {
		f.Close()
		t.Error("LockData follows a symbolic link")
	}
}

// TestLockDataUnsupported checks that a file system with no locks does not
// stop a helper, and that each other error does.
func TestLockDataUnsupported(t *testing.T) {
	old := flock
	t.Cleanup(func() { flock = old })
	for _, errno := range []unix.Errno{unix.ENOLCK, unix.ENOTSUP, unix.EOPNOTSUPP, unix.ENOSYS} {
		flock = func(int, int) error { return errno }
		dir := t.TempDir()
		l, err := LockData(dir)
		if err != nil || !errors.Is(l.Unsupported, errno) {
			t.Fatalf("%v: %+v, %v", errno, l, err)
		}
		// The driver still finds the helper with the PID in the file.
		if data, err := os.ReadFile(filepath.Join(dir, LockFile)); err != nil || string(data) != strconv.Itoa(os.Getpid())+"\n" {
			t.Errorf("%v: the lock has %q, %v", errno, data, err)
		}
		if err := WaitUnlocked(context.Background(), dir, 0); err != nil {
			t.Errorf("%v: WaitUnlocked: %v", errno, err)
		}
		l.Close()
	}
	flock = func(int, int) error { return unix.EIO }
	if l, err := LockData(t.TempDir()); !errors.Is(err, unix.EIO) {
		t.Errorf("EIO: %+v, %v", l, err)
	}
}

func TestDataLockClear(t *testing.T) {
	dir := t.TempDir()
	l, err := LockData(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Clear()
	if data, err := os.ReadFile(filepath.Join(dir, LockFile)); err != nil || len(data) != 0 {
		t.Errorf("the lock has %q, %v", data, err)
	}
	// The lock stays until the process ends. The error has no PID.
	var locked *LockedError
	if err := WaitUnlocked(context.Background(), dir, 0); !errors.As(err, &locked) || locked.PID != 0 {
		t.Errorf("WaitUnlocked: %v", err)
	}
	if strings.Contains(locked.Error()+locked.Hint(), " 0") || locked.Hint() == "" {
		t.Errorf("error %q, hint %q", locked, locked.Hint())
	}
	// A helper with no lock, in a test, has nothing to clear.
	var none *DataLock
	none.Clear()
	if err := none.Close(); err != nil {
		t.Error(err)
	}
}

func TestWaitUnlocked(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, d := range []string{filepath.Join(dir, "none"), dir} {
		if err := WaitUnlocked(ctx, d, 0); err != nil {
			t.Errorf("no lock file in %s: %v", d, err)
		}
	}
	l, err := LockData(dir)
	if err != nil {
		t.Fatal(err)
	}
	var locked *LockedError
	if err := WaitUnlocked(ctx, dir, 0); !errors.As(err, &locked) || locked.PID != os.Getpid() {
		t.Errorf("WaitUnlocked: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := WaitUnlocked(canceled, dir, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled wait: %v", err)
	}
	time.AfterFunc(100*time.Millisecond, func() { l.Close() })
	if err := WaitUnlocked(ctx, dir, 10*time.Second); err != nil {
		t.Errorf("the lock ended: %v", err)
	}
	// An old PID stays in the file when a helper gets a signal. It is not
	// a lock.
	if err := WaitUnlocked(ctx, dir, 0); err != nil {
		t.Errorf("an old lock file: %v", err)
	}
}
