//go:build !linux && !darwin && !windows

package daemon

import (
	"log/slog"
	"runtime"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/sandbox"
)

// errNoBackend is the error of a template unpack with no backend: an
// unavailable error that names the system, for example "Sandpit has no
// sandbox backend for freebsd".
var errNoBackend error = sandbox.NoBackendError(runtime.GOOS)

// makeDrivers returns no backend. The gVisor and libkrun backends work only
// on Linux, the vz backend only on macOS, and the openvmm backend only on
// Windows. A create then fails with a clear error of the manager.
func makeDrivers(paths.Paths, func() config.Settings, *slog.Logger) (map[string]backend.Driver, error) {
	return map[string]backend.Driver{}, nil
}
