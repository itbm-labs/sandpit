package gvisor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// libDir holds the binaries of a package install.
const libDir = "/usr/lib/sandpit"

// sidecarDir is the folder next to runsc with the binaries that runsc
// starts (the sentry, the gofer helpers). Recent gVisor releases need it.
const sidecarDir = "gvisor-bin"

// Places to look for runsc after the settings and PATH. Tests change it.
var runscFallbacks = []string{libDir + "/runsc", "/usr/local/bin/runsc"}

// findRunsc finds runsc: the settings path, then PATH, then the package
// folder, then /usr/local/bin. It returns the real path (no links), and
// checks that the sidecar folder is next to it.
func (d *driver) findRunsc() (string, error) {
	s := d.settings()
	var candidates []string
	if s.Runsc.Path != "" {
		candidates = []string{s.Runsc.Path}
	} else {
		if p, err := exec.LookPath("runsc"); err == nil {
			candidates = append(candidates, p)
		}
		candidates = append(candidates, runscFallbacks...)
	}
	var firstErr error
	for _, c := range candidates {
		p, err := realExecutable(c)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if fi, err := os.Stat(filepath.Join(filepath.Dir(p), sidecarDir)); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("runsc at %s has no %s folder next to it; install the complete gVisor release (runsc and %s) in the same folder",
				p, sidecarDir, sidecarDir)
		}
		return p, nil
	}
	if s.Runsc.Path != "" {
		return "", fmt.Errorf("runsc.path in the settings: %w", firstErr)
	}
	return "", errors.New("runsc (gVisor) is not installed; install it from https://gvisor.dev/docs/user_guide/install/ " +
		"or set runsc.path in settings.yaml")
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
	exe, err := os.Executable()
	if err != nil {
		return "the daemon"
	}
	return exe
}

// parsePID reads a PID file: a decimal number and an optional new line.
func parsePID(data []byte) (int, error) {
	s := strings.TrimSuffix(string(data), "\n")
	if s == "" || len(s) > 10 || strings.TrimLeft(s, "0123456789") != "" {
		return 0, errors.New("bad PID file")
	}
	pid, err := strconv.Atoi(s)
	if err != nil || pid <= 1 {
		return 0, errors.New("bad PID file")
	}
	return pid, nil
}
