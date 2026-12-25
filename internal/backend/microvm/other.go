//go:build unix && !linux && !darwin

package microvm

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// On a Unix system other than Linux and macOS, the driver has no VMM. The
// functions below only tell that the libkrun backend needs Linux.

var errNeedsLinux = errors.New("the libkrun backend needs Linux")

// helperKind is empty: there is no helper.
const helperKind = ""

// backendName is the backend name of the driver.
const backendName = Name

// helperCommand is the subcommand of the libkrun helper. No helper runs on
// this system.
const helperCommand = "krun"

func startProcess(string, []string, *os.File, bool) (*exec.Cmd, error) { return nil, errNeedsLinux }

func isHelper(int, string) bool { return false }

func helperRunDir(int, string, string) string { return "" }

func dialSocket(context.Context, string) (net.Conn, error) { return nil, errNeedsLinux }

func killHelper(int) {}

func (d *driver) setVMM(*vmmconf.VM) error { return errNeedsLinux }

// Check tells that the backend needs Linux.
func (d *driver) Check(context.Context) backend.Check {
	return backend.Check{Name: Name, Reason: errNeedsLinux.Error()}
}

// BuildDisk needs Linux.
func (d *driver) BuildDisk(context.Context, []templates.Layer, string) error { return errNeedsLinux }

// ExportChanges needs Linux.
func (d *driver) ExportChanges(context.Context, string, backend.ExportOptions, io.Writer) (backend.ExportStats, error) {
	return backend.ExportStats{}, errNeedsLinux
}
