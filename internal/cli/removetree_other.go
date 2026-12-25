//go:build !linux

package cli

import (
	"context"
	"os"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// removeTree removes a file or a folder of Sandpit. All of them belong to the
// user on this system.
func removeTree(_ context.Context, _ paths.Paths, tree string) error {
	err := os.RemoveAll(tree)
	if err == nil {
		return nil
	}
	makeRemovable(tree)
	if os.RemoveAll(tree) == nil {
		return nil
	}
	return err
}

// mountsBelow finds no mounts on this system. Sandpit makes none in its
// folders.
func mountsBelow(string) []string { return nil }
