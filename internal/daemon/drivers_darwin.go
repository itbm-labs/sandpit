package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/microvm"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// errNoBackend is the error of a template unpack with no backend. On
// macOS, the vz backend starts each sandbox from a base disk, so the
// daemon never unpacks the layers of a template on the host.
var errNoBackend = errors.New("no sandbox backend on this host unpacks templates; the vz backend uses base disks that a builder VM makes")

// makeDrivers returns the backends of this OS: vz (Virtualization.framework)
// on macOS. gVisor and libkrun need Linux. The daemon has the driver also
// when the backend does not work on the host. The check of the driver tells
// why.
func makeDrivers(p paths.Paths, settings func() config.Settings, log *slog.Logger) (map[string]backend.Driver, error) {
	var libDir string
	if exe, err := os.Executable(); err == nil {
		libDir = releaseLibDir(exe)
	}
	v, err := microvm.New(microvm.Options{Paths: p, Settings: settings, Logger: log, LibDir: libDir})
	if err != nil {
		return nil, fmt.Errorf("make the vz backend: %w", err)
	}
	return map[string]backend.Driver{microvm.NameVZ: v}, nil
}

// releaseLibName is the guest kernel in the folder of the files of the vz
// backend: Image on Apple silicon and bzImage on an Intel Mac.
var releaseLibName = microvm.VZKernelName(runtime.GOARCH)

// releaseLibDir returns the folder of the files of the vz backend (the
// guest kernel and guest/<arch>/mke2fs). /usr/lib on macOS belongs to the system, so
// each install keeps these files near the daemon binary exe.
// releaseLibDir tries these folders, in this order:
//
//   - the folder of exe;
//   - lib/sandpit in the folder of exe (the release archive);
//   - ../lib/sandpit from the folder of exe (an install in a prefix, for
//     example /usr/local or /opt/homebrew).
//
// It returns the first folder that has the kernel as a regular file. When no
// folder has it, it returns "", and the driver uses /usr/lib/sandpit, where
// the check of the driver then finds no kernel.
func releaseLibDir(exe string) string {
	dir := filepath.Dir(exe)
	for _, d := range []string{dir, filepath.Join(dir, "lib", "sandpit"), filepath.Join(dir, "..", "lib", "sandpit")} {
		if fi, err := os.Stat(filepath.Join(d, releaseLibName)); err == nil && fi.Mode().IsRegular() {
			return filepath.Clean(d)
		}
	}
	return ""
}
