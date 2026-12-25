//go:build unix || windows

package helperproc

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Helper is the running helper of a sandbox (Search.Find).
type Helper struct {
	// PID is the process ID, or 0 when no helper runs.
	PID int
	// Since is the time of the PID file: the start of the helper.
	Since time.Time
	// RuntimeDir is the runtime folder with the sockets of the helper. It
	// is not Search.RuntimeDir when a daemon with another runtime folder
	// started the helper. It is empty when that folder is not safe to use:
	// another user can change it.
	RuntimeDir string
	// Lost tells that the PID file of the helper is not in its runtime
	// folder, or that RuntimeDir is empty. The sockets are then gone too,
	// or soon will be.
	Lost bool
}

// Search finds the running helper of a sandbox. A daemon that starts again
// can have another runtime folder than the earlier daemon: a new version
// can have another default folder, and XDG_RUNTIME_DIR can change. The
// system can also remove the runtime folder while the helper runs. In both
// cases the helper still has the disk of the sandbox, so the driver must
// find it.
type Search struct {
	// RuntimeDir is the runtime folder of the sandbox for this daemon.
	RuntimeDir string
	// DataDir is the data folder of the sandbox, with the lock of the
	// helper (vmmconf.LockData).
	DataDir string
	// Earlier are the runtime folders of the sandbox for the daemons of
	// earlier versions, whose helpers have no lock.
	Earlier []string
	// RunOf returns the runtime folder of the running helper pid of the
	// sandbox. It returns "" when pid is not a helper of the sandbox: a
	// PID file can be old, and another program can have the PID now.
	RunOf func(pid int) string
}

// Find returns the running helper. The PID is 0 when no helper runs. Find
// returns an error when it can read none of the PID files: a helper that
// ends by itself removes them.
func (s Search) Find() (Helper, error) {
	files := []string{filepath.Join(s.RuntimeDir, vmmconf.PIDFile), filepath.Join(s.DataDir, vmmconf.LockFile)}
	for _, d := range s.Earlier {
		files = append(files, filepath.Join(d, vmmconf.PIDFile))
	}
	var first error
	read := false
	for _, p := range files {
		pid, at, err := ReadPIDFile(p)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		read = true
		run := s.RunOf(pid)
		if run == "" {
			continue
		}
		h := Helper{PID: pid, Since: at, RuntimeDir: run}
		if filepath.Clean(run) != filepath.Clean(s.RuntimeDir) && !safeRuntimeDir(run) {
			h.RuntimeDir, h.Lost = "", true
			return h, nil
		}
		if h.Lost = !hasPIDFile(run, p); h.Lost {
			// A helper that ends by itself removes its PID from the lock,
			// and then helper.pid. Its end can come between the two reads.
			if again, _, _ := ReadPIDFile(p); again != pid {
				continue
			}
		}
		return h, nil
	}
	if !read {
		return Helper{}, first
	}
	return Helper{}, nil
}

// hasPIDFile tells if the PID file of a helper is in its runtime folder
// run. Find read the PID from the file p.
func hasPIDFile(run, p string) bool {
	pidFile := filepath.Join(run, vmmconf.PIDFile)
	if p == pidFile {
		return true
	}
	_, err := os.Lstat(pidFile)
	return !errors.Is(err, fs.ErrNotExist)
}

// safeRuntimeDir tells if the runtime folder run of a sandbox, and the
// runtime folder of the daemon that holds it, belong to this user and to no
// other one. run comes from the command line of a process.
func safeRuntimeDir(run string) bool {
	return paths.CheckRuntimeDir(filepath.Dir(filepath.Dir(run))) == nil && paths.CheckRuntimeDir(run) == nil
}
