//go:build unix

package review

import (
	"io/fs"
	"os"
	"runtime"
	"syscall"
)

// caseFold tells that the host file system can ignore case in names. The
// file systems of macOS normally do, so Apply refuses names that such a
// file system cannot tell apart. It is a variable for the tests.
var caseFold = runtime.GOOS == "darwin" || runtime.GOOS == "ios"

// openNoBlock is the flag that opens a file without a wait, so that a
// FIFO that replaced a file does not stop Apply.
const openNoBlock = syscall.O_NONBLOCK

// hostOwner gives the owner of the new entries of Apply: the owner of the
// workspace folder when the daemon runs as root. Otherwise the new entries
// get the user of the daemon, and hostOwner gives no owner.
func hostOwner(root *os.Root) owner {
	if os.Geteuid() != 0 {
		return owner{}
	}
	fi, err := root.Stat(".")
	if err != nil {
		return owner{}
	}
	uid, gid, ok := statOwner(fi)
	return owner{uid: uid, gid: gid, ok: ok}
}

// statOwner gives the user and group IDs of a host entry.
func statOwner(fi fs.FileInfo) (uid, gid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// linkCount gives the number of hard links of a host file.
func linkCount(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}
