//go:build !unix

package vmmconf

import (
	"context"
	"time"
)

// WaitUnlocked does nothing: only the helpers of Linux and macOS take the
// lock of the data folder (LockData).
func WaitUnlocked(context.Context, string, time.Duration) error { return nil }
