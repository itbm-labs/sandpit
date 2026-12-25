package gvisor

import (
	"os"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
	"github.com/itbm-labs/sandpit/internal/nsexec"
)

// sidecarDir is the folder next to runsc with the binaries that runsc
// starts (the sentry, the gofer helpers). Recent gVisor releases need it.
const sidecarDir = runscpath.SidecarDir

// Places to look for runsc after the settings and PATH. Tests change it.
var runscFallbacks = runscpath.Places(daemonExe())

// daemonExe returns the program of this process, or "".
func daemonExe() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
}

// findRunsc finds runsc: the settings path, then PATH, then the library
// folder of a tarball or a prefix, then the package folder, then
// /usr/local/bin. It returns the real path (no links) of the first runsc
// that has the sidecar folder next to it (runscpath.Find). sandpit doctor
// uses the same search.
func (d *driver) findRunsc() (string, error) {
	return runscpath.Find(runscpath.OS(), d.settings().Runsc.Path, runscFallbacks)
}

// findBinary finds a Sandpit binary (nsexec.FindBinary).
func findBinary(name, explicit string) (string, error) { return nsexec.FindBinary(name, explicit) }
