package gvisor

import (
	"context"
	"errors"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/ownership"
)

var _ backend.OwnerFixer = (*driver)(nil)

// GiveBack implements backend.OwnerFixer. A daemon that runs as root makes no
// files of subordinate IDs.
func (d *driver) GiveBack(ctx context.Context, paths []string, o ownership.Options) (ownership.Report, error) {
	if len(paths) == 0 {
		return ownership.Report{}, nil
	}
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return ownership.Report{}, err
	}
	rep, err := ownership.GiveBack(ctx, vmmPath, paths, o)
	if errors.Is(err, ownership.ErrUnsupported) {
		return ownership.Report{}, nil
	}
	return rep, err
}
