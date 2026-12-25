package sandbox

import (
	"context"
	"errors"
	"fmt"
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
	te.setCheck(te.drv, backend.Check{Name: "gvisor", Reason: "cannot make a test file"})
	_, err := te.m.Create(bg, CreateRequest{Name: "f-box", Agent: "shell", Workspace: workspaceDir(t, "f")})
	var xerr *Error
	if !errors.As(err, &xerr) || !strings.Contains(xerr.Message, diskspace.Message) || xerr.Hint != diskspace.Hint {
		t.Errorf("a create with a full disk: %v", err)
	}
}

// TestDiskFull checks that each step that makes a template tells the user
// about a full disk, and not about the network. The backend gives the error:
// the unpacked files are larger than the downloads, so a disk becomes full
// there first.
func TestDiskFull(t *testing.T) {
	vm := newFakeVM()
	oe := newOfficialEnv(t, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{backendGVisor: te.drv, vm.name: vm}
	})
	vm.mu.Lock()
	vm.buildErr = fmt.Errorf("unpack layer 3 of 6: write x: %w", syscall.ENOSPC)
	vm.mu.Unlock()
	check := func(what string, e *Error, want string) {
		t.Helper()
		if e == nil {
			t.Errorf("%s: no error", what)
			return
		}
		if e.Code != CodeUnavailable || !strings.HasPrefix(e.Message, want) ||
			!strings.Contains(e.Message, "layer 3 of 6") || !strings.HasPrefix(e.Hint, "Free some disk space") {
			t.Errorf("%s: code %s\nerror %q\nhint %q", what, e.Code, e.Message, e.Hint)
		}
	}
	failed := func(req CreateRequest) *Error {
		t.Helper()
		req.Mode, req.Backend = ModeMountless, vm.name
		op, err := oe.m.Create(bg, req)
		if err != nil {
			t.Fatal(err)
		}
		if op = oe.wait(op); op.State != OpFailed {
			t.Fatalf("operation %+v", op)
		}
		return op.Err
	}
	tpl := "oci-layout:" + oe.layout + ":shell"
	check("an official template", failed(CreateRequest{Agent: "kiro"}), "not enough free disk space to make the official template kiro: ")
	check("a pull", failed(CreateRequest{Agent: "shell", Template: tpl}), "cannot pull the template "+tpl+": "+diskspace.Message+": ")

	// The store has the template for the other backend, so a start makes the
	// disk.
	oe.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Template: tpl, Backend: backendGVisor})
	sb := oe.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Template: tpl, Backend: vm.name, Name: "shell-vm"})
	op, err := oe.m.Start(bg, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("a disk of a stored template", oe.wait(op).Err, "not enough free disk space to make the base disk of the template ")
}
