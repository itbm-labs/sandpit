//go:build unix

package agentconfig

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openNoBlock makes the open of a named pipe return at once.
const openNoBlock = syscall.O_NONBLOCK

// systemFolder tells if the user of the daemon cannot change the folder p: it
// belongs to another user, and the user has no right to write in it. The top
// folder is always such a folder, also for a daemon of the user root.
func systemFolder(p string) bool {
	if isTop(p) {
		return true
	}
	fi, err := os.Stat(p)
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) != os.Geteuid() && unix.Access(p, unix.W_OK) != nil
}
