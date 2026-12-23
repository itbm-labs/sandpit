//go:build unix

package workspace

import (
	"os"
	"testing"
)

// folderLock takes rights on a folder away from the user of the test.
type folderLock struct {
	name  string
	apply func(t *testing.T, dir string)
}

func chmodLock(name string, perm os.FileMode) folderLock {
	return folderLock{name, func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Chmod(dir, perm); err != nil {
			t.Fatal(err)
		}
	}}
}

var (
	// lockRead: the user can search the folder, but not list it.
	lockRead = chmodLock("not readable", 0o311)
	// lockWrite: the user cannot add, remove or rename an entry.
	lockWrite = chmodLock("not writable", 0o555)
)

// unlockFolder gives the user all rights on dir again.
func unlockFolder(dir string) { _ = os.Chmod(dir, 0o755) }

// needLocks skips a test when the locks have no effect.
func needLocks(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root can read and change each folder")
	}
}
