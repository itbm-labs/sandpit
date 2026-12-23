package krun

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// ErrUnsupported is the error of Open in a build with no libkrun support:
// a build without cgo, or a build for another system than Linux.
var ErrUnsupported = errors.New("the libkrun backend needs a cgo build of sandpit-vmm")

// LogLevel is the level of the libkrun log.
type LogLevel uint32

// The log levels of libkrun (KRUN_LOG_LEVEL_*).
const (
	LogOff LogLevel = iota
	LogError
	LogWarn
	LogInfo
	LogDebug
	LogTrace
)

// MaxInitBytes is the largest init binary that the binding gives to the
// guest.
const MaxInitBytes = 256 << 20

// checkLibPath makes sure that a library path is absolute and clean, so
// that the dynamic loader opens that file and does not search for it.
func checkLibPath(what, p string) error {
	if p == "" || strings.IndexByte(p, 0) >= 0 || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("the %s path %q is not an absolute clean path; Sandpit loads the library only by its absolute path", what, p)
	}
	return nil
}

// checkVM checks the parts of the description that libkrun needs, after
// vmspec.VM.Validate.
func checkVM(vm *vmspec.VM) error {
	if vm == nil {
		return errors.New("no VM description")
	}
	if err := vm.Validate(); err != nil {
		return err
	}
	if vm.InitPath == "" {
		return errors.New("init_path is empty; libkrun needs the init binary")
	}
	if vm.Kernel != "" {
		return fmt.Errorf("kernel is %q; libkrun takes the kernel from libkrunfw, so leave kernel empty", vm.Kernel)
	}
	return nil
}
