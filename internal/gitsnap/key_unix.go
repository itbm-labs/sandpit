//go:build linux || darwin

package gitsnap

import (
	"io/fs"
	"os"
	"syscall"
)

// openNoBlock opens a file without a wait, so that a FIFO that replaced a
// file does not stop a Save.
const openNoBlock = syscall.O_NONBLOCK

// owner gives the owner of the new files of a Restore: the owner of the
// workspace folder when the daemon runs as root.
func owner(root *os.Root) (uid, gid int, ok bool) {
	if os.Geteuid() != 0 {
		return 0, 0, false
	}
	fi, err := root.Stat(".")
	if err != nil {
		return 0, 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// keyOf returns the state of a file for a check of a later change. strong
// tells that the key has the change time, which no program can set.
func keyOf(fi fs.FileInfo) (k fileKey, strong bool) {
	k = fileKey{mode: fi.Mode(), size: fi.Size(), mtime: fi.ModTime().UnixNano()}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return k, false
	}
	k.ctime, k.ino = changeTime(st), uint64(st.Ino)
	return k, true
}
