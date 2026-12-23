package cli

import (
	"context"
	"errors"
	"time"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// lockPoll is the time between two tries to take a build lock.
const lockPoll = 500 * time.Millisecond

// lockFile takes an exclusive lock (LockFileEx) on the file path, and makes
// the file when it does not exist. It refuses a link at path. When another
// process holds the lock, it calls waiting once and tries again until ctx
// ends. Windows releases the lock when the process ends, so a lock never
// stays after a crash. waiting can be nil.
func lockFile(ctx context.Context, path string, waiting func()) (func(), error) {
	f, err := winsec.OpenLockFile(path)
	if err != nil {
		return nil, err
	}
	told := false
	for {
		err := winsec.LockFile(f, false)
		if err == nil {
			return func() {
				_ = winsec.UnlockFile(f)
				f.Close()
			}, nil
		}
		if !errors.Is(err, winsec.ErrLocked) {
			f.Close()
			return nil, err
		}
		if !told && waiting != nil {
			waiting()
		}
		told = true
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}
