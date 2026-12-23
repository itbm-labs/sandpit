package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"syscall"
	"testing"
)

func TestIsDiskFull(t *testing.T) {
	wrap := func(n syscall.Errno) error { return &fs.PathError{Op: "write", Path: "x", Err: n} }
	for _, tc := range []struct {
		name, goos string
		err        error
		want       bool
	}{
		{"ENOSPC on Linux", "linux", wrap(syscall.ENOSPC), true},
		{"ENOSPC on Windows", "windows", wrap(syscall.ENOSPC), true},
		{"ERROR_DISK_FULL", "windows", wrap(112), true},
		{"ERROR_HANDLE_DISK_FULL", "windows", wrap(39), true},
		{"112 on Linux", "linux", wrap(112), false},
		{"39 on macOS", "darwin", wrap(39), false},
		{"another Windows error", "windows", wrap(5), false},
		{"no number", "windows", errors.New("the disk is full"), false},
		{"no error", "windows", nil, false},
	} {
		if got := isDiskFullOn(tc.goos, tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestDiskFullImports checks that each import gives the error of a full
// disk for the Windows error number.
func TestDiskFullImports(t *testing.T) {
	setHostOS(t, "windows")
	full := &fs.PathError{Op: "write", Path: "x", Err: windowsDiskFull}
	for name, xerr := range map[string]*Error{
		"template import":        importError(context.Background(), "a:1", full),
		"template of a move":     moveTemplateError(context.Background(), full),
		"staged template import": importStageError(full, &importReader{}),
		"staged sandbox import":  moveStageError(full, &importReader{}),
	} {
		if xerr == nil || xerr.Code != CodeUnavailable || !strings.Contains(xerr.Message, "not enough free disk space") {
			t.Errorf("%s: %+v", name, xerr)
		}
	}
}
