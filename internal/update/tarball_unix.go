//go:build unix

package update

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// checkOwner tells if dir belongs to this user. Root also must not replace
// the files of another user: they would then belong to root.
func checkOwner(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) == os.Geteuid() {
		return nil
	}
	owner := strconv.Itoa(int(st.Uid))
	if u, err := user.LookupId(owner); err == nil {
		owner = u.Username
	}
	return &PermissionError{Dir: dir, Owner: owner, Err: os.ErrPermission}
}

// lock stops a second update of the same install. The lock is on the parent
// folder, so it leaves no file, and it ends with the process.
func lock(dir string) (unlock func(), err error) {
	parent := filepath.Dir(dir)
	f, err := os.Open(parent)
	if err != nil {
		return nil, &PermissionError{Dir: dir, Err: err}
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	switch {
	case errors.Is(err, unix.EWOULDBLOCK):
		f.Close()
		return nil, ErrBusy
	case err != nil:
		// Some network file systems have no lock on a folder. An update
		// without it is still safe for one user at a time.
		return func() { f.Close() }, nil
	}
	return func() { f.Close() }, nil
}
