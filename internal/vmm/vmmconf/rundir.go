package vmmconf

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
)

// The helper can write to the runtime folder of its sandbox, so the entries
// of that folder are not trusted: a helper that was taken over could put
// symbolic links or FIFOs there. The functions below work in an os.Root of
// the runtime folder, so that they never follow a link out of it, and they
// remove an entry that is not a real folder instead of using it.

// MakeDir makes the folder name in root with mode perm if it does not
// exist. An entry with that name that is not a real folder (a symbolic
// link, a file) goes first. MakeDir does not change an existing folder.
func MakeDir(root *os.Root, name string, perm os.FileMode) error {
	fi, err := root.Lstat(name)
	switch {
	case err == nil && fi.IsDir():
		return nil
	case err == nil:
		if err := root.Remove(name); err != nil {
			return fmt.Errorf("remove %s, which is not a folder: %w", name, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := root.Mkdir(name, perm); err != nil {
		return err
	}
	if fi, err := root.Lstat(name); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a folder after mkdir: %v", name, err)
	}
	return nil
}

// ClearDir removes all entries of the folder name in root, but not the
// folder. When name is not a real folder (for example a symbolic link),
// ClearDir removes the entry name itself. A missing name is not an error.
func ClearDir(root *os.Root, name string) error {
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return root.Remove(name)
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return err
	}
	var first error
	for _, n := range names {
		// RemoveAll removes links and does not follow them.
		if err := root.RemoveAll(path.Join(name, n)); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// CreateLog makes a new, empty log file name in root for writing in append
// mode. An old entry with that name goes first; the new file is made with
// O_EXCL, so it is never a link.
func CreateLog(root *os.Root, name string) (*os.File, error) {
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
}
