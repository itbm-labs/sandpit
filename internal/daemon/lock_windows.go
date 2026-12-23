package daemon

import (
	"errors"
	"os"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// lockFile takes an exclusive lock on f with no wait (LockFileEx). The lock
// ends when the file closes or the process ends. The lock does not cover
// the content, so another daemon can read the PID in the file.
func lockFile(f *os.File) error {
	err := winsec.LockFile(f, false)
	if errors.Is(err, winsec.ErrLocked) {
		return errLocked
	}
	return err
}

// openPIDFile opens the PID file at path for reading and writing, and
// makes it when it does not exist. It refuses a link at path. Other
// handles can remove the file while it is open (FILE_SHARE_DELETE): a
// daemon that stops removes its PID file while it holds the lock, and
// os.OpenFile does not let it do that on Windows.
func openPIDFile(path string) (*os.File, error) { return winsec.OpenLockFile(path) }

// processAlive tells if a process with this ID runs.
func processAlive(pid int) bool { return winsec.ProcessAlive(pid) }
