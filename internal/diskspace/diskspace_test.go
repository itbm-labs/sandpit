package diskspace

import (
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
	"testing"
)

func TestIsFull(t *testing.T) {
	wrap := func(n syscall.Errno) error { return &fs.PathError{Op: "write", Path: "x", Err: n} }
	for _, tc := range []struct {
		name, goos string
		err        error
		want       bool
	}{
		{"ENOSPC on Linux", "linux", wrap(syscall.ENOSPC), true},
		{"ENOSPC on Windows", "windows", wrap(syscall.ENOSPC), true},
		{"a disk quota on macOS", "darwin", wrap(syscall.EDQUOT), true},
		{"ERROR_DISK_FULL", "windows", wrap(112), true},
		{"ERROR_HANDLE_DISK_FULL", "windows", wrap(39), true},
		{"112 on Linux", "linux", wrap(112), false},
		{"39 on macOS", "darwin", wrap(39), false},
		{"another Windows error", "windows", wrap(5), false},
		{"no number", "windows", errors.New("the disk is full"), false},
		{"no error", "windows", nil, false},
	} {
		if got := IsFullOn(tc.goos, tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if !IsFull(wrap(syscall.ENOSPC)) || IsFull(wrap(syscall.EACCES)) {
		t.Error("IsFull is not IsFullOn for this system")
	}
}

func TestFree(t *testing.T) {
	n, err := Free(t.TempDir())
	if err != nil || n <= 0 {
		t.Errorf("Free = %d, %v", n, err)
	}
	if _, err := Free(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("Free of a missing folder")
	}
}
