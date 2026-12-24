//go:build unix

package vmmconf

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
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
	if _, err := LockData(dir); !errors.Is(err, ErrLocked) {
		t.Fatalf("a second lock: %v", err)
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
