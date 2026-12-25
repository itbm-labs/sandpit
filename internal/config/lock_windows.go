package config

import (
	"errors"
	"os"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

func openLock(path string) (*os.File, error) { return winsec.OpenLockFile(path) }

// tryLock takes an exclusive lock on f (LockFileEx). It returns false when
// another program holds the lock. Windows releases the lock when the process
// ends, so a lock never stays after a crash.
func tryLock(f *os.File) (bool, error) {
	err := winsec.LockFile(f, false)
	if errors.Is(err, winsec.ErrLocked) {
		return false, nil
	}
	return err == nil, err
}

func unlockFile(f *os.File) {
	_ = winsec.UnlockFile(f)
	_ = f.Close()
}
