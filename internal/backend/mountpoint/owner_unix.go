//go:build !windows

package mountpoint

import (
	"io/fs"
	"syscall"
)

// owner returns the owner of the file with the information fi.
func owner(fi fs.FileInfo) (uid, gid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}
