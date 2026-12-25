package diskcopy

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// cloneImage makes the new file dst as a clone of the file src. The error
// is errNoClone when the file system cannot clone.
func cloneImage(src, dst string) error {
	for {
		err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, unix.EINTR):
		case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EXDEV), errors.Is(err, unix.ENOSYS):
			return errNoClone
		default:
			return &os.PathError{Op: "clonefile", Path: src, Err: err}
		}
	}
}

// syncFile writes the data of f to the disk.
func syncFile(f *os.File) error { return f.Sync() }
