package sandbox

import (
	"fmt"
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
)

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
		if e.Code != CodeUnavailable || !strings.HasPrefix(e.Message, "not enough free disk space "+want) ||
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
	check("an official template", failed(CreateRequest{Agent: "kiro"}), "to make the official template kiro: ")
	check("a pull", failed(CreateRequest{Agent: "shell", Template: tpl}), "to pull the template "+tpl+": ")

	// The store has the template for the other backend, so a start makes the
	// disk.
	oe.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Template: tpl, Backend: backendGVisor})
	sb := oe.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Template: tpl, Backend: vm.name, Name: "shell-vm"})
	op, err := oe.m.Start(bg, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("a disk of a stored template", oe.wait(op).Err, "to make the base disk of the template ")
}
