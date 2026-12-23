//go:build unix || windows

package microvm

import (
	"fmt"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/backend"
)

var _ backend.DiskMover = (*driver)(nil)

// DiskFile returns the path of the read-write disk image of the sandbox
// id: disk.img in its data folder. The file need not exist. A move import
// writes it before the first start, and Prepare keeps a disk image that
// exists. The ID must be a valid sandbox ID, so that the path stays in the
// data folder. A sandbox whose root reset waits for the next start (see
// resetroot.go) gives an error, because its disk has an old upper layer.
func (d *driver) DiskFile(id string) (string, error) {
	data, _, err := d.dirs(id)
	if err != nil {
		return "", err
	}
	if reset, err := resetPending(data); err != nil {
		return "", err
	} else if reset {
		return "", fmt.Errorf("sandbox %s: %w", id, errResetPending)
	}
	return filepath.Join(data, diskFile), nil
}
