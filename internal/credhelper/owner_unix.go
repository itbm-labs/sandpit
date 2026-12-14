//go:build unix

package credhelper

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// ownerRule tells which users can own a helper program and its folders:
// root and the user ID uid, the daemon user. Tests set another uid.
type ownerRule struct{ uid int }

// defaultOwnerRule trusts root and the user of the daemon.
func defaultOwnerRule() ownerRule { return ownerRule{uid: os.Getuid()} }

// trusted tells if the user ID can own a helper program or its folder.
func (r ownerRule) trusted(uid uint32) bool { return uid == 0 || int64(uid) == int64(r.uid) }

// check checks the owner and the mode of a helper program (dir false) or
// of a folder (dir true). It follows a symbolic link to a folder, but not
// to a program: the caller gives the path of a program with no links. It
// returns the problem, or "".
func (r ownerRule) check(path string, dir bool) string {
	var fi fs.FileInfo
	var err error
	if dir {
		fi, err = os.Stat(path)
	} else {
		fi, err = os.Lstat(path)
	}
	if err != nil {
		return fmt.Sprintf("cannot examine %s: %v", path, pathErr(err))
	}
	kind := "the helper program"
	switch {
	case dir && !fi.IsDir():
		return fmt.Sprintf("%s is not a folder", path)
	case dir:
		kind = "the folder"
	case !fi.Mode().IsRegular():
		return fmt.Sprintf("%s is not a regular file", path)
	case fi.Mode().Perm()&0o111 == 0:
		return fmt.Sprintf("%s is not executable", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Sprintf("cannot read the owner of %s %s", kind, path)
	}
	if !r.trusted(st.Uid) {
		return fmt.Sprintf("%s %s belongs to user %d; it must belong to user %d (the daemon user) or to root", kind, path, st.Uid, r.uid)
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Sprintf("the group or other users can write to %s %s (mode %04o)", kind, path, perm)
	}
	return ""
}
