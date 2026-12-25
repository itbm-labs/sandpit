// Package nsexec starts the short commands and the helper of sandpit-vmm in
// new namespaces. The daemon and the command line use it.
package nsexec

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
)

const (
	// EnvSync tells sandpit-vmm to wait for one byte on file descriptor 3
	// before it continues. The parent writes the byte after it wrote the
	// user namespace maps.
	EnvSync = "SANDPIT_VMM_SYNC"
	// EnvStage tells sandpit-vmm that it executed itself again in the
	// mapped user namespace. The driver does not set it.
	EnvStage = "SANDPIT_VMM_STAGE"
)

// FindBinary finds a Sandpit binary: the explicit path, then the folder of
// the running executable, then PATH, then /usr/lib/sandpit. It returns the
// real path (no links).
func FindBinary(name, explicit string) (string, error) {
	if explicit != "" {
		p, err := RealExecutable(explicit)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return p, nil
	}
	var candidates []string
	exe, err := os.Executable()
	if err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), name))
		// The command line can be a link, for example of Homebrew.
		if real, err := filepath.EvalSymlinks(exe); err == nil && real != exe {
			candidates = append(candidates, filepath.Join(filepath.Dir(real), name))
		}
	} else {
		exe = "the running program"
	}
	if p, err := exec.LookPath(name); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, filepath.Join(runscpath.LibDir, name))
	for _, c := range candidates {
		if p, err := RealExecutable(c); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s is not installed: it is not next to %s, not in PATH and not in %s", name, exe, runscpath.LibDir)
}

// RealExecutable returns the absolute real path of an executable file.
func RealExecutable(p string) (string, error) {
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
