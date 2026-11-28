//go:build !linux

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
// not_implemented error that names the phase of the backend of this
// system, for example "The Virtualization.framework backend comes in
// phase 2 of the Sandpit roadmap."
var errNoBackend error = sandbox.NoBackendError(runtime.GOOS)

// makeDrivers returns no backend: phase 1 has only the gVisor backend for
// Linux. A create then fails with a clear error of the manager.
func makeDrivers(paths.Paths, func() config.Settings, *slog.Logger) (map[string]backend.Driver, error) {
	return map[string]backend.Driver{}, nil
}
