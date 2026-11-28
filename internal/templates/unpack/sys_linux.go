//go:build linux

package unpack

import (
	"archive/tar"
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// errSkipDevice tells that the process may not make the device node.
var errSkipDevice = errors.New("device node skipped")

// mknodAt makes the device node or FIFO base in folder d.
func mknodAt(d *os.File, base string, hdr *tar.Header) error {
	var mode uint32
	switch hdr.Typeflag {
	case tar.TypeChar:
		mode = unix.S_IFCHR
	case tar.TypeBlock:
		mode = unix.S_IFBLK
	case tar.TypeFifo:
		mode = unix.S_IFIFO
	}
	mode |= uint32(hdr.Mode & 0o777)
	dev := unix.Mkdev(uint32(hdr.Devmajor), uint32(hdr.Devminor))
	err := control(d, func(fd int) error {
		return unix.Mknodat(fd, base, mode, int(dev))
	})
	if hdr.Typeflag != tar.TypeFifo && (errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES)) {
		// No CAP_MKNOD, for example in a user namespace.
		return errSkipDevice
	}
	if err != nil {
		return &os.PathError{Op: "mknodat", Path: base, Err: err}
	}
	return nil
}

// lutimesAt sets the times of the symbolic link base in folder d. It does
// not follow the link.
func lutimesAt(d *os.File, base string, atime, mtime time.Time) error {
	ts := []unix.Timespec{timespec(atime), timespec(mtime)}
	err := control(d, func(fd int) error {
		return unix.UtimesNanoAt(fd, base, ts, unix.AT_SYMLINK_NOFOLLOW)
	})
	if err != nil {
		return &os.PathError{Op: "utimensat", Path: base, Err: err}
	}
	return nil
}

func timespec(t time.Time) unix.Timespec {
	if t.IsZero() {
		return unix.Timespec{Nsec: unix.UTIME_OMIT}
	}
	return unix.NsecToTimespec(t.UnixNano())
}

// setXattrs sets extended attributes on an open file. Errors are ignored,
// because the attributes are optional.
func setXattrs(f *os.File, attrs map[string]string) {
	_ = control(f, func(fd int) error {
		for k, v := range attrs {
			_ = unix.Fsetxattr(fd, k, []byte(v), 0)
		}
		return nil
	})
}

func control(f *os.File, fn func(fd int) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := rc.Control(func(fd uintptr) { ferr = fn(int(fd)) }); err != nil {
		return err
	}
	return ferr
}
