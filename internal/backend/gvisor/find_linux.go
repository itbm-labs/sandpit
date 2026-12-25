package gvisor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
)

// libDir holds the binaries of a package install.
const libDir = runscpath.LibDir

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

// realExecutable returns the absolute real path of an executable file.
func realExecutable(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
		return "", fmt.Errorf("%s is not an executable file", real)
	}
	return real, nil
}

// findBinary finds a Sandpit binary: the explicit path, then the folder of
// the running executable, then PATH, then /usr/lib/sandpit.
func findBinary(name, explicit string) (string, error) {
	if explicit != "" {
		p, err := realExecutable(explicit)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return p, nil
	}
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), name))
	}
	if p, err := exec.LookPath(name); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, filepath.Join(libDir, name))
	for _, c := range candidates {
		if p, err := realExecutable(c); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s is not installed: it is not next to %s, not in PATH and not in %s", name, exeName(), libDir)
}

func exeName() string {
	if exe := daemonExe(); exe != "" {
		return exe
	}
	return "the daemon"
}
