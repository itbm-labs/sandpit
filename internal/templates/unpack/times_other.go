//go:build !linux && !darwin

package unpack

import (
	"os"
	"time"
)

// lutimesAt does nothing on this OS.
func lutimesAt(*os.File, string, time.Time, time.Time) error { return nil }
