//go:build unix || windows

package microvm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/backend"
)

// The root reset of a recreate.
//
// A recreate removes the changes of a sandbox to its root file system. The
// upper layer of the root overlay is upper/ on the read-write disk, so the
// host cannot remove it: ext4 is not a file system that the host can read
// on each system. The read-write disk also holds the Docker storage
// (docker/), the shadow folders (shadow/<n>) and the review overlay
// (review/), and a recreate must keep them. Thus ResetRoot does not
// remove disk.img. It writes the marker file resetRootFile in the data
// folder of the sandbox. The next Start sets BootConfig.ResetRoot, and
// stage 0 of sandpit-init then removes upper/ and work/ before it mounts
// the overlay. Start removes the marker when the guest agent answers.
//
// A sandbox with the marker has an old upper layer on its disk, so
// ExportChanges and DiskFile refuse it until it started once.

// resetRootFile is the name of the marker file of a root reset in the data
// folder of a sandbox. It is a fixed name, never a name from the guest.
const resetRootFile = "reset-root"

// errResetPending is the error of an export of a sandbox whose root reset
// waits for the next start.
var errResetPending = errors.New("a recreate reset the root file system of the sandbox, " +
	"and the reset applies at the next start; start the sandbox once, then try again")

// ResetRoot removes the changes of the stopped sandbox id to its root file
// system at its next start, and keeps the other data of its disk. The
// sandbox manager calls it for a recreate.
func (d *driver) ResetRoot(_ context.Context, id string) error {
	data, _, err := d.dirs(id)
	if err != nil {
		return err
	}
	unlock := d.lock(id)
	defer unlock()
	if st, _ := d.status(id); st.State == backend.StateRunning {
		return fmt.Errorf("sandbox %s is running; stop it before the reset of its root file system", id)
	}
	if err := ensureDir(data, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(data)
	if err != nil {
		return err
	}
	defer root.Close()
	// The marker has no content, so an open of a marker that exists
	// changes nothing.
	f, err := root.OpenFile(resetRootFile, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("mark the root reset: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("mark the root reset: %w", err)
	}
	return nil
}

// resetPending tells if the data folder data has the marker of a root
// reset. Only a regular file counts.
func resetPending(data string) (bool, error) {
	fi, err := os.Lstat(filepath.Join(data, resetRootFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !fi.Mode().IsRegular():
		return false, fmt.Errorf("%s in the data folder of the sandbox is not a regular file", resetRootFile)
	}
	return true, nil
}

// clearReset removes the marker of a root reset from the data folder data.
func clearReset(data string) error {
	if err := os.Remove(filepath.Join(data, resetRootFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
