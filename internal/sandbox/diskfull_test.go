package sandbox

import (
	"context"
	"io/fs"
	"strings"
	"syscall"
	"testing"
)

// TestDiskFullImports checks that each import gives the error of a full
// disk for the Windows error number.
func TestDiskFullImports(t *testing.T) {
	setHostOS(t, "windows")
	// ERROR_DISK_FULL
	full := &fs.PathError{Op: "write", Path: "x", Err: syscall.Errno(112)}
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
