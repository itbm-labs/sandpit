//go:build unix

package microvm

import (
	"os"
	"syscall"
)

// The file operations of the driver that differ between Unix and Windows.

// createNoFollow makes the new file p for reading and writing, with mode
// 0600. It fails when p exists, also when p is a symbolic link.
func createNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
}

// openNoFollow opens the file p for reading. It does not follow a
// symbolic link at p.
func openNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// openWriteNoFollow opens the file p for writing. It does not follow a
// symbolic link at p.
func openWriteNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_WRONLY|syscall.O_NOFOLLOW, 0)
}

// setSparse marks the new file f as a sparse file. On Unix, a file with a
// hole is sparse with no mark, so setSparse does nothing.
func setSparse(*os.File) error { return nil }

// allocatedBytes returns the disk space of the regular file p with the
// information fi: its allocated blocks, st_blocks x 512.
func allocatedBytes(_ string, fi os.FileInfo) (int64, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fi.Size(), nil
	}
	return int64(st.Blocks) * 512, nil
}

// fileOwner returns the owner and the group of the file with the
// information fi.
func fileOwner(fi os.FileInfo) (uid, gid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// executable tells if the file with the information fi has an execute
// bit.
func executable(fi os.FileInfo) bool { return fi.Mode()&0o111 != 0 }
