// Package runscpath finds the runsc binary of gVisor. The gVisor backend
// and sandpit doctor both use it, so that doctor reports the runsc that the
// backend runs.
package runscpath

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// LibDir holds the binaries of a package install.
const LibDir = "/usr/lib/sandpit"

// TestedRelease is the gVisor release that the packages contain and that
// Sandpit is tested with: PINNED_RELEASE in scripts/fetch-runsc.sh.
const TestedRelease = "20261116"

// SidecarDir is the folder next to runsc with the binaries that runsc
// starts (the sentry, the gofer helpers). Recent gVisor releases need it.
const SidecarDir = "gvisor-bin"

// Fallbacks are the places to look for runsc after PATH: the package
// folder, then /usr/local/bin.
var Fallbacks = []string{LibDir + "/runsc", "/usr/local/bin/runsc"}

// Places returns the places to look for runsc after PATH for the daemon
// program exe: the folders of an install that does not use LibDir, then
// Fallbacks. The folders are the ones where the daemon also looks for the
// files of the microVM backend:
//
//   - the folder of exe (make install with LIBDIR equal to BINDIR);
//   - lib/sandpit in the folder of exe (the release tarball);
//   - ../lib/sandpit from the folder of exe (an install in a prefix).
//
// With an empty exe, it returns only Fallbacks.
func Places(exe string) []string {
	var out []string
	if exe != "" {
		dir := filepath.Dir(exe)
		for _, d := range []string{dir, filepath.Join(dir, "lib", "sandpit"), filepath.Join(dir, "..", "lib", "sandpit")} {
			if p := filepath.Join(d, "runsc"); !slices.Contains(Fallbacks, filepath.ToSlash(p)) {
				out = append(out, p)
			}
		}
	}
	return append(out, Fallbacks...)
}

// ErrNotInstalled tells that no candidate is an executable file.
var ErrNotInstalled = errors.New("runsc (gVisor) is not installed; sandpit doctor tells how to install it")

// NoSidecarError tells that runsc files were found, but none has the
// SidecarDir folder next to it.
type NoSidecarError struct {
	// Paths are the real paths of the runsc files, in the search order.
	Paths []string
}

func (e *NoSidecarError) Error() string {
	return fmt.Sprintf("runsc at %s has no %s folder next to it; install the complete gVisor release (runsc and %s) in one folder "+
		"(the Sandpit packages put it in %s), or set runsc.path in settings.yaml",
		strings.Join(e.Paths, " and at "), SidecarDir, SidecarDir, LibDir)
}

// Host is the file system access of Find. Tests replace it.
type Host struct {
	LookPath func(string) (string, error)
	Stat     func(string) (fs.FileInfo, error)
	// EvalSymlinks resolves links. When it is nil, Find resolves none.
	EvalSymlinks func(string) (string, error)
}

// OS is the Host of the real file system.
func OS() Host {
	return Host{LookPath: exec.LookPath, Stat: os.Stat, EvalSymlinks: filepath.EvalSymlinks}
}

// Find finds runsc and returns its absolute real path (no links).
//
// When explicit (runsc.path of the settings) is set, it is the only
// candidate, and it must have the SidecarDir folder next to its real path.
// Else the candidates are runsc in PATH, then places (see Places), and Find
// takes the first that is an executable file with the SidecarDir folder next to its
// real path. So an older runsc in PATH, for example the runsc of the
// distribution in /usr/bin, does not hide the runsc of the package.
func Find(h Host, explicit string, places []string) (string, error) {
	if explicit != "" {
		p, err := realExecutable(h, explicit)
		if err == nil && !hasSidecar(h, p) {
			err = &NoSidecarError{Paths: []string{p}}
		}
		if err != nil {
			return "", fmt.Errorf("runsc.path in the settings: %w", err)
		}
		return p, nil
	}
	var candidates []string
	if h.LookPath != nil {
		if p, err := h.LookPath("runsc"); err == nil {
			candidates = append(candidates, p)
		}
	}
	candidates = append(candidates, places...)
	var noSidecar []string
	for _, c := range candidates {
		p, err := realExecutable(h, c)
		if err != nil {
			continue
		}
		if hasSidecar(h, p) {
			return p, nil
		}
		if !slices.Contains(noSidecar, p) {
			noSidecar = append(noSidecar, p)
		}
	}
	if len(noSidecar) > 0 {
		return "", &NoSidecarError{Paths: noSidecar}
	}
	return "", ErrNotInstalled
}

// realExecutable returns the absolute real path of an executable file.
func realExecutable(h Host, p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real := abs
	if h.EvalSymlinks != nil {
		if real, err = h.EvalSymlinks(abs); err != nil {
			return "", err
		}
	}
	fi, err := h.Stat(real)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
		return "", fmt.Errorf("%s is not an executable file", real)
	}
	return real, nil
}

func hasSidecar(h Host, runsc string) bool {
	fi, err := h.Stat(filepath.Join(filepath.Dir(runsc), SidecarDir))
	return err == nil && fi.IsDir()
}
