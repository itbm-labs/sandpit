//go:build !linux && !darwin && !freebsd && !windows

package move

import "os"

// dataRanges calls add for each run of blocks of the file f of size bytes
// that are not all zeros. It reads the whole file.
func dataRanges(f *os.File, size int64, add func(off, end int64) error) error {
	return zeroRanges(f, size, add)
}

// createNoFollow makes the new file p for reading and writing, with mode
// 0600. It fails when p exists.
func createNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
}

// setSparse does nothing on this system.
func setSparse(*os.File) error { return nil }
