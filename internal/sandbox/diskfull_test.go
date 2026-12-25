package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/diskspace"
)

// TestDiskFullImports checks that each import gives the error of a full
// disk for the Windows error number.
func TestDiskFullImports(t *testing.T) {
	setHostOS(t, "windows")
	full := &fs.PathError{Op: "write", Path: "x", Err: diskspace.WindowsDiskFull}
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

// TestDiskFullErrors checks that the errors of a create, a start and a save
// name the full disk and not another cause.
func TestDiskFullErrors(t *testing.T) {
	te := newTestEnv(t)
	sb := &Sandbox{ID: "0123456789ab", Name: "box"}
	full := &fs.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}
	// The error of a helper process has only the text.
	text := errors.New("the helper failed: write x: " + syscall.ENOSPC.Error())
	for name, err := range map[string]error{
		"start":       te.mi.startError(sb, full, bg),
		"pull":        pullError("a:1", full),
		"pull helper": pullError("a:1", text),
		"other":       asError(full, CodeInternal),
		"save commit": saveResultError(bg, "box", nil, saveResult{commitErr: full}),
		"save filter": saveResultError(bg, "box", nil, saveResult{filterErr: full}),
	} {
		var xerr *Error
		if !errors.As(err, &xerr) || xerr.Code != CodeUnavailable || xerr.Hint != diskspace.Hint ||
			!strings.Contains(xerr.Message, diskspace.Message) {
			t.Errorf("%s: %+v", name, err)
		}
	}

	// The text alone can be another limit of the host, so the free space
	// decides.
	te.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	if xerr := te.mi.startError(sb, text, bg); xerr.Code != CodeInternal || strings.Contains(xerr.Message, diskspace.Message) {
		t.Errorf("a helper error with free disk space: %+v", xerr)
	}
	te.mi.diskFree = func(string) (int64, error) { return 4096, nil }
	if xerr := te.mi.startError(sb, text, bg); !strings.Contains(xerr.Message, diskspace.Message) {
		t.Errorf("a helper error with no free disk space: %+v", xerr)
	}

	// The test of a backend writes files. With a full disk, the backend is
	// not the problem.
	te.drv.mu.Lock()
	te.drv.check = backend.Check{Name: "gvisor", Reason: "cannot make a test file"}
	te.drv.mu.Unlock()
	_, err := te.m.Create(bg, CreateRequest{Name: "f-box", Agent: "shell", Workspace: workspaceDir(t, "f")})
	var xerr *Error
	if !errors.As(err, &xerr) || !strings.Contains(xerr.Message, diskspace.Message) || xerr.Hint != diskspace.Hint {
		t.Errorf("a create with a full disk: %v", err)
	}
}
