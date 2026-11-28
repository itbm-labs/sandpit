//go:build unix

package paths

import (
	"os"
	"syscall"
)

// ownerOf returns the user ID of the owner of a file.
func ownerOf(fi os.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// othersCanWrite tells if the group or other users can write to a folder.
func othersCanWrite(fi os.FileInfo) bool { return fi.Mode().Perm()&0o022 != 0 }
