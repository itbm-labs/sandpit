package config

import (
	"errors"
	"path/filepath"
	"time"
)

// The daemon and the CLI can change the settings file at the same time. Each
// one takes a lock before it reads the file, and keeps it until the new file
// is in place. An editor of the user does not know the lock, so ReplaceFile
// also compares the content of the file.

const (
	// lockWait is the longest time to wait for the lock. A change takes some
	// milliseconds, but a program can stop with the lock, for example after
	// Ctrl+Z.
	lockWait = 10 * time.Second
	lockPoll = 5 * time.Millisecond
)

// ErrLocked is the error for a settings file that another program has locked
// for a long time.
var ErrLocked = errors.New("another program changes the settings file and does not end")

// lockSettings takes the lock of the settings file at path, and returns the
// function that releases it. The lock file is next to path, also when path
// is a symbolic link, so that no lock file goes into a folder of dotfiles.
// On a file system with no locks, and in a folder where the user cannot
// write, there is no lock: then the comparison in ReplaceFile is the only
// protection.
func lockSettings(path string) (unlock func(), err error) {
	f, err := openLock(filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".lock"))
	if err != nil {
		return func() {}, nil
	}
	for end := time.Now().Add(lockWait); ; time.Sleep(lockPoll) {
		ok, err := tryLock(f)
		switch {
		case ok:
			return func() { unlockFile(f) }, nil
		case err != nil:
			f.Close()
			return func() {}, nil
		case time.Now().After(end):
			f.Close()
			return nil, ErrLocked
		}
	}
}
