package secrets

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// fileLock is a lock (LockFileEx) on a lock file next to the secret file.
// It stops two processes from changing the secret file at the same time.
type fileLock struct{ f *os.File }

func lockFile(path string) (*fileLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := winsec.OpenLockFile(path)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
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
