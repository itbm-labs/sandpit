//go:build unix

package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// checkPluginProgram checks that only root and the daemon user can change
// the program of a driver plug-in. The daemon checks the SHA-256 digest of
// the program before it starts it. Another user who can write to the
// program, or to the folder that holds it, could replace the program
// after that check. So the program, its folder in the settings and its
// folder after the symbolic links must each belong to root or to the
// daemon user, and the group and other users must not be able to write to
// them. The program must be a regular file.
func checkPluginProgram(path string) error {
	uid := os.Getuid()
	dir := filepath.Dir(path)
	if err := checkPluginOwner(dir, true, uid); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("cannot follow the links of the plug-in program %s: %v", path, pathCause(err))
	}
	if rd := filepath.Dir(real); rd != filepath.Clean(dir) {
		if err := checkPluginOwner(rd, true, uid); err != nil {
			return err
		}
	}
	return checkPluginOwner(real, false, uid)
}

// checkPluginOwner checks the owner and the mode of a plug-in program
// (folder false) or of a folder (folder true). It follows a symbolic link
// to a folder, but not to a program: the caller gives the path of the
// program with no links. uid is the daemon user.
func checkPluginOwner(path string, folder bool, uid int) error {
	var fi fs.FileInfo
	var err error
	what := "the plug-in program"
	if folder {
		what = "the folder of the plug-in program"
		fi, err = os.Stat(path)
	} else {
		fi, err = os.Lstat(path)
	}
	switch {
	case err != nil:
		return fmt.Errorf("cannot examine %s %s: %v", what, path, pathCause(err))
	case folder && !fi.IsDir():
		return fmt.Errorf("%s %s is not a folder", what, path)
	case !folder && !fi.Mode().IsRegular():
		return fmt.Errorf("%s %s is not a regular file", what, path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot read the owner of %s %s", what, path)
	}
	if st.Uid != 0 && int64(st.Uid) != int64(uid) {
		return fmt.Errorf("%s %s belongs to user %d; it must belong to root or to the daemon user (%d)", what, path, st.Uid, uid)
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("the group or other users can write to %s %s (mode %04o); remove their write access, for example with: chmod go-w %s", what, path, perm, path)
	}
	return nil
}

// pathCause returns the cause of a path error with no path, because the
// caller names the path.
func pathCause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
