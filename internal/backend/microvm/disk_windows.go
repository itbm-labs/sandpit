package microvm

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/vmm/diskusage"
)

// The file operations of the driver that differ between Unix and Windows.

// createNoFollow makes the new file p for reading and writing. It fails
// when p exists, also when p is a symbolic link or a junction: with
// O_CREATE and O_EXCL, Go opens the file with CREATE_NEW and
// FILE_FLAG_OPEN_REPARSE_POINT.
func createNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
}

// openNoFollow opens the file p for reading. A symbolic link or another
// reparse point at p opens as itself, so the caller sees that it is not a
// regular file.
func openNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

// openWriteNoFollow opens the file p for writing, as openNoFollow does for
// reading.
func openWriteNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_WRONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

// setSparse marks the new file f as a sparse file (FSCTL_SET_SPARSE), so
// that the next Truncate allocates no clusters. A file system with no
// sparse files, for example FAT, is an error: a disk image there would use
// all its size at once.
func setSparse(f *os.File) error {
	var n uint32
	err := windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &n, nil)
	if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return errors.New("the file system cannot make sparse files; put the Sandpit data folder on an NTFS or ReFS drive")
	}
	return err
}

// allocatedBytes returns the disk space of the regular file p: its
// allocated clusters, which diskusage.Measure reads from the open file.
func allocatedBytes(p string, _ os.FileInfo) (int64, error) {
	n, _, err := diskusage.Measure(context.Background(), p)
	return n, err
}

// fileOwner tells that Windows has no owner IDs of Unix.
func fileOwner(os.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }

// executable tells if the file with the information fi can be a program.
// Windows has no execute bits, so each regular file can be one.
func executable(fi os.FileInfo) bool { return fi.Mode().IsRegular() }
