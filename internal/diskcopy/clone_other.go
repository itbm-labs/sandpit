//go:build !linux && !darwin

package diskcopy

import "os"

// cloneImage always gives errNoClone: Sandpit has no clone for this system.
func cloneImage(_, _ string) error { return errNoClone }

// syncFile does nothing: only a clone needs it.
func syncFile(*os.File) error { return nil }
