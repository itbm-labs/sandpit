//go:build unix

package templates

import (
	"io/fs"
	"syscall"
)

// fileUsage returns the bytes that a file uses on disk and its inode key.
func fileUsage(fi fs.FileInfo) (int64, [2]uint64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fi.Size(), [2]uint64{}, false
	}
	return int64(st.Blocks) * 512, [2]uint64{uint64(st.Dev), uint64(st.Ino)}, true
}
