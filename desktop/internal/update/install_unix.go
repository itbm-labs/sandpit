//go:build linux || darwin

package update

import (
	"os"
	"path/filepath"
	"syscall"
)

// euid returns the effective user ID. Tests change it.
var euid = os.Geteuid

// userWritable tells if the user of the app owns path and can write the
// folder that holds it, so that the Wails updater can put the new
// version in the place of path.
func userWritable(path string) (bool, string) {
	uid := euid()
	if uid == 0 {
		return false, noteRoot
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return false, noteMissing
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != uid {
		return false, noteManaged
	}
	// The updater writes the download into a new folder next to path,
	// and renames it to path.
	if syscall.Access(filepath.Dir(path), 0x2 /* W_OK */) != nil {
		return false, noteManaged
	}
	return true, ""
}
