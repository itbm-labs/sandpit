package diskspace

import (
	"errors"
	"io/fs"
	"path/filepath"
	"runtime"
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
		{"no disk quota left", "linux", wrap(syscall.EDQUOT), true},
		{"ENOSPC on Windows", "windows", wrap(syscall.ENOSPC), true},
		{"ERROR_DISK_FULL", "windows", wrap(112), true},
		{"ERROR_HANDLE_DISK_FULL", "windows", wrap(39), true},
		{"112 on Linux", "linux", wrap(112), false},
		{"39 on macOS", "darwin", wrap(39), false},
		{"another Windows error", "windows", wrap(5), false},
		{"no number", "windows", errors.New("the disk is full"), false},
		{"no error", "windows", nil, false},
	} {
		if got := IsFull(tc.goos, tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFree(t *testing.T) {
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("the free disk space is not known on " + runtime.GOOS)
	}
	n, err := Free(t.TempDir())
	if err != nil || n <= 0 {
		t.Errorf("Free = %d, %v", n, err)
	}
	if n, err := Free(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Errorf("Free of a folder that does not exist = %d", n)
	}
}
