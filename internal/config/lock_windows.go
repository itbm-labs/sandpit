package config

import (
	"fmt"
	"os"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// fileLock is a lock (LockFileEx) on the lock file of the settings file. It
// stops two processes from changing the settings at the same time.
type fileLock struct{ f *os.File }

func lockFile(path string) (*fileLock, error) {
	f, err := winsec.OpenLockFile(path)
	if err != nil {
		return nil, fmt.Errorf("open the lock file: %w", err)
	}
	if err := winsec.LockFile(f, true); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return &fileLock{f: f}, nil
}

func (l *fileLock) unlock() {
	_ = winsec.UnlockFile(l.f)
	_ = l.f.Close()
}
