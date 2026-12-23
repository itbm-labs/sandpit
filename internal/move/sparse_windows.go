package move

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// dataRanges calls add for each run of blocks of the file f of size bytes
// that are not all zeros. It reads the whole file.
func dataRanges(f *os.File, size int64, add func(off, end int64) error) error {
	return zeroRanges(f, size, add)
}

// createNoFollow makes the new file p for reading and writing. It fails
// when p exists, also when p is a symbolic link or a junction: with
// O_CREATE and O_EXCL, Go opens the file with CREATE_NEW and
// FILE_FLAG_OPEN_REPARSE_POINT.
func createNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
}

// setSparse marks the new file f as a sparse file (FSCTL_SET_SPARSE), so
// that Truncate allocates no clusters and the ranges that WriteSparse
// skips use no space. A file system with no sparse files, for example
// FAT, is an error.
func setSparse(f *os.File) error {
	var n uint32
	err := windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &n, nil)
	if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return errors.New("the file system cannot make sparse files; put the Sandpit data folder on an NTFS or ReFS drive")
	}
	return err
}
