//go:build unix

package vmmconf

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLockDisks(t *testing.T) {
	old := diskLockWait
	t.Cleanup(func() { diskLockWait = old })
	diskLockWait = 0
	dir := t.TempDir()
	first, err := LockDisks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockDisks(dir); !errors.Is(err, ErrDisksInUse) {
		t.Fatalf("a second lock: %v", err)
	}
	// Another sandbox has its own lock.
	other, err := LockDisks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other.Close()

	// The second helper waits until the first one ends.
	diskLockWait = 10 * time.Second
	go func() {
		time.Sleep(100 * time.Millisecond)
		first.Close()
	}()
	second, err := LockDisks(dir)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

func TestLockDisksLink(t *testing.T) {
	dir, target := t.TempDir(), filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, diskLockFile)); err != nil {
		t.Fatal(err)
	}
	if f, err := LockDisks(dir); err == nil {
		f.Close()
		t.Error("LockDisks follows a symbolic link")
	}
}
