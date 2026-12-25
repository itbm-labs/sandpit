// Package realpath finds the real path of a file on each system.
//
// On Windows, filepath.EvalSymlinks does not follow a junction (since
// Go 1.23): it returns the path of the junction itself, and an error for
// a path below a junction. A check that compares the result with a
// protected folder then passes for a junction to that folder. Any user can
// make a junction, with no special right. Eval follows it.
//
// Host code uses Eval in place of filepath.EvalSymlinks. The test
// TestNoDirectEvalSymlinks lists the exceptions.
package realpath

import (
	"io/fs"
	"os"
	"runtime"
	"strings"
)

// Eval returns the path of p with no symbolic link in it, and on Windows
// also with no junction, no short name (RUNNER~1), no subst drive and no
// \\?\ prefix, where Windows gives such a path. It gives an error when p
// does not exist. On other systems, Eval is filepath.EvalSymlinks.
func Eval(p string) (string, error) { return eval(p) }

// Same tells if two paths from Eval are the same file or folder. Eval keeps the
// letter case that the user typed, but the disk of a Mac does not know the
// letter case: ~/projects/app and ~/Projects/app can be one folder. Two
// folders that differ only in the letter case, on a disk that knows it, are
// not the same.
func Same(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.EqualFold(a, b) {
		return false
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

// Long returns the path p with each short name of Windows (8.3), for example
// RUNNER~1, changed to the long name of the same entry, and with the folder
// behind the drive letter when the letter is from subst. It does not follow a
// symbolic link or a junction: the name of the link stays in the path. When
// Windows cannot expand p, and on other systems, Long returns p.
func Long(p string) string { return long(p) }

// MayLink tells if an entry with the mode m from Lstat can be a link to
// another path: a symbolic link, or on Windows an entry that can be a
// junction. os.Readlink gives the target of a junction, and an error for an
// irregular entry that is not a link.
func MayLink(m fs.FileMode) bool { return mayLink(runtime.GOOS, m) }

func mayLink(goos string, m fs.FileMode) bool {
	return m&fs.ModeSymlink != 0 || goos == "windows" && m&fs.ModeIrregular != 0
}
