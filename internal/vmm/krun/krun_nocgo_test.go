//go:build !(linux && cgo)

package krun

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

func TestUnsupported(t *testing.T) {
	l, err := Open("/usr/lib/sandpit/libkrun.so.1", "/usr/lib/sandpit/libkrunfw.so.5")
	if l != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Open() = %v, %v", l, err)
	}
	if !strings.Contains(err.Error(), "needs a cgo build of sandpit-vmm") {
		t.Errorf("error %q", err)
	}
	if runtime.GOOS != "linux" && !strings.Contains(err.Error(), "on Linux") {
		t.Errorf("error %q does not name Linux", err)
	}
	var lib Lib
	vm := &vmspec.VM{}
	c, err := lib.Configure(vm)
	if c != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Configure() = %v, %v", c, err)
	}
	var ctx Context
	for _, err := range []error{lib.InitLog(2, LogWarn), lib.Check(vm), lib.Run(vm), ctx.Start(), ctx.Free()} {
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("error %v, want ErrUnsupported", err)
		}
	}
}
