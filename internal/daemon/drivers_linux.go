package daemon

import (
	"errors"
	"fmt"

	"github.com/itbm/sandpit/internal/backend"
	"github.com/itbm/sandpit/internal/backend/gvisor"
	"github.com/itbm/sandpit/internal/config"
	"github.com/itbm/sandpit/internal/paths"
)

// errNoBackend is the error of a template unpack with no backend.
var errNoBackend = errors.New("no sandbox backend is available on this host")

// makeDrivers returns the backends of this OS: gVisor on Linux.
func makeDrivers(p paths.Paths, settings func() config.Settings) (map[string]backend.Driver, error) {
	d, err := gvisor.New(gvisor.Options{Paths: p, Settings: settings})
	if err != nil {
		return nil, fmt.Errorf("make the gVisor backend: %w", err)
	}
	return map[string]backend.Driver{gvisor.Name: d}, nil
}
