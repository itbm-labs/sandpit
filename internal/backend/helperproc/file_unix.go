//go:build unix

package helperproc

import (
	"os"

	"golang.org/x/sys/unix"
)

// openNoFollow opens p for reading. It refuses a symbolic link, and does
// not wait for a writer when p is a FIFO. The caller checks the file type.
func openNoFollow(p string) (*os.File, error) {
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	return os.NewFile(uintptr(fd), p), nil
}
