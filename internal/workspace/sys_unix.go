//go:build unix

package workspace

import (
	"io/fs"
	"os"
	"syscall"
)

// noBlock is the flag of an open that does not wait when the file is a FIFO.
const noBlock = syscall.O_NONBLOCK

// openNoBlock opens a file to read, and does not wait when the file is a
// FIFO.
func openNoBlock(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// linkCount returns the number of hard links of a file.
func linkCount(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}

// deviceOf returns the device of a path.
func deviceOf(p string) (uint64, bool) {
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		return 0, false
	}
	return uint64(st.Dev), true
}

// fileID returns the device and inode of a file.
func fileID(fi fs.FileInfo) ([2]uint64, bool) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return [2]uint64{uint64(st.Dev), uint64(st.Ino)}, true
	}
	return [2]uint64{}, false
}

// fileOwner returns the owner of a file.
func fileOwner(fi fs.FileInfo) (int, int, bool) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), int(st.Gid), true
	}
	return 0, 0, false
}

// pathLinkCount returns the number of hard links of the file p. fi is the
// Lstat of p.
func pathLinkCount(_ string, fi fs.FileInfo) uint64 { return linkCount(fi) }

// pathFileID returns the device and inode of the file p. fi is the Lstat
// of p.
func pathFileID(_ string, fi fs.FileInfo) ([2]uint64, bool) { return fileID(fi) }

// rootFileID returns the device and inode of the folder of the open root.
// fi is the Stat of "." in the root.
func rootFileID(_ *os.Root, fi fs.FileInfo) ([2]uint64, bool) { return fileID(fi) }
