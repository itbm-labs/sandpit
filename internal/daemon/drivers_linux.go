package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/gvisor"
	"github.com/itbm-labs/sandpit/internal/backend/microvm"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// errNoBackend is the error of a template unpack with no backend.
var errNoBackend = errors.New("no sandbox backend is available on this host")

// makeDrivers returns the backends of this OS: gVisor and libkrun on
// Linux. The daemon has both drivers also when a backend does not work on
// the host. The check of each driver tells why.
func makeDrivers(p paths.Paths, settings func() config.Settings, log *slog.Logger) (map[string]backend.Driver, error) {
	g, err := gvisor.New(gvisor.Options{Paths: p, Settings: settings, Logger: log})
	if err != nil {
		return nil, fmt.Errorf("make the gVisor backend: %w", err)
	}
	var libDir string
	if exe, err := os.Executable(); err == nil {
		libDir = releaseLibDir(exe)
	}
	k, err := microvm.New(microvm.Options{Paths: p, Settings: settings, Logger: log, LibDir: libDir})
	if err != nil {
		return nil, fmt.Errorf("make the libkrun backend: %w", err)
	}
	return map[string]backend.Driver{gvisor.Name: g, microvm.Name: k}, nil
}

// releaseLibName is the libkrun library in the folder of the files of the
// libkrun backend.
const releaseLibName = "libkrun.so.1"

// releaseLibDir returns the folder of the files of the libkrun backend
// (libkrun, libkrunfw and guest/<arch>/mke2fs) for an install that does
// not use /usr/lib/sandpit. exe is the daemon binary. releaseLibDir tries
// these folders, in this order:
//
//   - the folder of exe (make install with LIBDIR equal to BINDIR);
//   - lib/sandpit in the folder of exe (the release archive);
//   - ../lib/sandpit from the folder of exe (an install in a prefix).
//
// It returns the first folder that has libkrun.so.1 as a regular file.
// When no folder has it, it returns "", and the driver uses
// /usr/lib/sandpit.
func releaseLibDir(exe string) string {
	dir := filepath.Dir(exe)
	for _, d := range []string{dir, filepath.Join(dir, "lib", "sandpit"), filepath.Join(dir, "..", "lib", "sandpit")} {
		if fi, err := os.Stat(filepath.Join(d, releaseLibName)); err == nil && fi.Mode().IsRegular() {
			return filepath.Clean(d)
		}
	}
	return ""
}
