package vmmconf

import (
	"errors"
	"fmt"
)

// ErrLocked tells that another process holds the lock of the data folder
// of a sandbox (LockData). The error is a *LockedError.
var ErrLocked = errors.New("another process uses the disk of the sandbox")

// LockedError is ErrLocked with the process that holds the lock.
type LockedError struct {
	// PID is the process ID in the lock file, or 0 when the file has none:
	// a helper that ends by itself removes its PID first (DataLock.Clear).
	PID int
}

func (e *LockedError) Error() string {
	if e.PID <= 0 {
		return "an earlier helper still uses the disk of the sandbox"
	}
	return fmt.Sprintf("the process %d still uses the disk of the sandbox", e.PID)
}

// Unwrap makes errors.Is(err, ErrLocked) work.
func (e *LockedError) Unwrap() error { return ErrLocked }

// Hint tells the user what to do.
func (e *LockedError) Hint() string {
	if e.PID <= 0 {
		return "Wait some seconds, then try again."
	}
	return fmt.Sprintf("Wait until the process ends, or end it with: kill %d. Then try again.", e.PID)
}
