//go:build unix

package policy

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// hookOwner tells which users can own a hook program and its folders:
// root and the user ID uid, the daemon user. Tests set another uid.
type hookOwner struct{ uid int }

// defaultHookOwner trusts root and the user of the daemon.
func defaultHookOwner() hookOwner { return hookOwner{uid: os.Getuid()} }

// trusted tells if the user ID can own a hook program or its folder.
func (o hookOwner) trusted(uid uint32) bool { return uid == 0 || int64(uid) == int64(o.uid) }

// check checks the owner and the mode of a hook program (dir false) or of
// a folder (dir true). It follows a symbolic link to a folder, but not to
// a program: the caller gives the path of a program with no links. It
// returns the problem, or "".
func (o hookOwner) check(path string, dir bool) string {
	var fi fs.FileInfo
	var err error
	if dir {
		fi, err = os.Stat(path)
	} else {
		fi, err = os.Lstat(path)
	}
	if err != nil {
		return fmt.Sprintf("cannot examine %s: %v", path, hookPathErr(err))
	}
	kind := "the hook program"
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
	if !o.trusted(st.Uid) {
		return fmt.Sprintf("%s %s belongs to user %d; it must belong to user %d (the daemon user) or to root", kind, path, st.Uid, o.uid)
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Sprintf("the group or other users can write to %s %s (mode %04o)", kind, path, perm)
	}
	return ""
}
