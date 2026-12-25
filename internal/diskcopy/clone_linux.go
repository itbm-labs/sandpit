package diskcopy

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// cloneImage makes the new file dst as a clone of the file src. The error
// is errNoClone when the file system cannot clone.
func cloneImage(src, dst string) error {
	in, err := os.OpenFile(src, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	err = cloneFD(int(out.Fd()), int(in.Fd()))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// cloneFD makes the empty file out share the blocks of the file in.
func cloneFD(out, in int) error {
	for {
		err := unix.IoctlFileClone(out, in)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, unix.EINTR):
		case isNoClone(err):
			return errNoClone
		default:
			return &os.PathError{Op: "clone", Path: "file", Err: err}
		}
	}
}

// isNoClone tells if err is the answer of a file system that cannot clone,
// or of two files that are not on one file system.
func isNoClone(err error) bool {
	for _, e := range []error{unix.EOPNOTSUPP, unix.ENOTTY, unix.EINVAL, unix.EXDEV, unix.ENOSYS, unix.EPERM} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// syncFile writes the data of f to the disk.
func syncFile(f *os.File) error { return f.Sync() }
