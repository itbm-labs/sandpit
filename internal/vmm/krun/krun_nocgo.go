//go:build !(linux && cgo)

package krun

import (
	"fmt"
	"runtime"

	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// Lib is a loaded libkrun. This build has no libkrun support, so Open
// always fails.
type Lib struct{}

// Open returns ErrUnsupported: this build has no libkrun support.
func Open(lib, fw string) (*Lib, error) { return nil, unsupported() }

// InitLog returns ErrUnsupported.
func (l *Lib) InitLog(fd int, level LogLevel) error { return unsupported() }

// Context is a configured libkrun context. This build has none.
type Context struct{}

// Configure returns ErrUnsupported.
func (l *Lib) Configure(vm *vmspec.VM) (*Context, error) { return nil, unsupported() }

// Start returns ErrUnsupported.
func (c *Context) Start() error { return unsupported() }

// Free returns ErrUnsupported.
func (c *Context) Free() error { return unsupported() }

// Check returns ErrUnsupported.
func (l *Lib) Check(vm *vmspec.VM) error { return unsupported() }

// Run returns ErrUnsupported.
func (l *Lib) Run(vm *vmspec.VM) error { return unsupported() }

func unsupported() error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("%w on Linux", ErrUnsupported)
	}
	return ErrUnsupported
}
