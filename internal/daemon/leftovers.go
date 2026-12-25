package daemon

import (
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// leftoverAge is the age at which a temporary file or test folder is left
// over: the program that made it stopped before it could remove it. Another
// program, for example the CLI, can make such a file while the daemon
// starts, and needs it for some seconds only.
const leftoverAge = 10 * time.Minute

// probePrefixes are the prefixes of the test folders of the backend checks:
// gvisor makes them in the folder of the sandboxes, and the microVM
// backends in the runtime folder.
var probePrefixes = []string{".probe-", ".krun-probe-", ".vz-probe-", ".ovm-"}

// removeLeftovers removes what a killed daemon left in the folders of p: the
// test folders of the backend checks, and the temporary files of atomic
// writes (atomicfile.Write and its like). The folders of the sandboxes, the
// blobs of the templates, the registry mirror and the imports have their own
// clean-up. A failure is only a line in the log.
func removeLeftovers(p paths.Paths, now time.Time, log *slog.Logger) {
	remove := func(dir string, match func(fs.DirEntry) bool) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return // The folder can be missing.
		}
		for _, e := range entries {
			if !match(e) {
				continue
			}
			fi, err := e.Info()
			if err != nil || now.Sub(fi.ModTime()) < leftoverAge {
				continue
			}
			file := filepath.Join(dir, e.Name())
			if err := os.RemoveAll(file); err != nil {
				log.Warn("cannot remove what a stopped daemon left", "file", file, "error", err)
				continue
			}
			log.Info("removed what a stopped daemon left", "file", file)
		}
	}
	for _, dir := range []string{p.SandboxesDir(), p.RuntimeDir} {
		remove(dir, isProbeFolder)
	}
	for _, dir := range []string{p.ConfigDir, p.DataDir, p.StateDir, p.TemplatesDir(), filepath.Join(p.TemplatesDir(), "layout")} {
		remove(dir, isTempFile)
	}
}

// isProbeFolder tells if e is a test folder of a backend check.
func isProbeFolder(e fs.DirEntry) bool {
	for _, prefix := range probePrefixes {
		if rest, ok := strings.CutPrefix(e.Name(), prefix); ok {
			return e.IsDir() && isDigits(rest)
		}
	}
	return false
}

// isTempFile tells if e is a temporary file of an atomic write:
// ".NAME.tmp-DIGITS".
func isTempFile(e fs.DirEntry) bool {
	name, digits, ok := strings.Cut(e.Name(), ".tmp-")
	return ok && e.Type().IsRegular() && len(name) > 1 && name[0] == '.' && isDigits(digits)
}

// isDigits tells if s has only digits, as the random part of os.CreateTemp
// and os.MkdirTemp has.
func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
