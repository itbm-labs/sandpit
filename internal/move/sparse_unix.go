//go:build linux || darwin || freebsd

package move

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// dataRanges calls add for each data range of the file f of size bytes. It
// asks the file system with SEEK_DATA and SEEK_HOLE. When the file system
// cannot tell, it reads the file and skips the blocks of zeros.
//
// On macOS, it always reads the file: APFS can report a hole where the file
// has data that a program wrote a short time before (GNU coreutils bugs
// 51857 and 61386), and the target of a move then gets a disk with zeros in
// that place.
func dataRanges(f *os.File, size int64, add func(off, end int64) error) error {
	if runtime.GOOS == "darwin" {
		return zeroRanges(f, size, add)
	}
	for off := int64(0); off < size; {
		d, err := f.Seek(off, unix.SEEK_DATA)
		switch {
		case errors.Is(err, unix.ENXIO):
			// No data after off.
			return nil
		case err != nil && off == 0 && (errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP)):
			return zeroRanges(f, size, add)
		case err != nil:
			return fmt.Errorf("move: find the data of the disk image: %w", err)
		case d >= size:
			return nil
		case d < off:
			return fmt.Errorf("move: the file system gave the data offset %d before %d", d, off)
		}
		h, err := f.Seek(d, unix.SEEK_HOLE)
		if err != nil {
			return fmt.Errorf("move: find the holes of the disk image: %w", err)
		}
		h = min(h, size)
		if h <= d {
			return fmt.Errorf("move: the file system gave the hole offset %d at or before the data offset %d", h, d)
		}
		if err := add(d, h); err != nil {
			return err
		}
		off = h
	}
	return nil
}

// createNoFollow makes the new file p for reading and writing, with mode
// 0600. It fails when p exists, also when p is a symbolic link.
func createNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
}

// setSparse marks the new file f as a sparse file. On Unix, a file with a
// hole is sparse with no mark, so setSparse does nothing.
func setSparse(*os.File) error { return nil }
