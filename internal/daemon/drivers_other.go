//go:build !linux && !darwin

package daemon

import (
	"log/slog"
	"runtime"

	"github.com/itbm/sandpit/internal/backend"
	"github.com/itbm/sandpit/internal/config"
	"github.com/itbm/sandpit/internal/paths"
	"github.com/itbm/sandpit/internal/sandbox"
)

// errNoBackend is the error of a template unpack with no backend: a
// not_implemented error that names the backend of this system, for
// example "The OpenVMM backend comes in phase 3 of the Sandpit roadmap."
var errNoBackend error = sandbox.NoBackendError(runtime.GOOS)

// makeDrivers returns no backend. The gVisor and libkrun backends work only
// on Linux, and the vz backend only on macOS. The OpenVMM backend for
// Windows comes in phase 3. A create then fails with a clear error of the
// manager.
func makeDrivers(paths.Paths, func() config.Settings, *slog.Logger) (map[string]backend.Driver, error) {
	return map[string]backend.Driver{}, nil
}
