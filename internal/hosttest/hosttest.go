// Package hosttest has helpers for tests that run on Linux, macOS and
// Windows.
//
// Most tests use the paths and the file modes of Unix. On Windows, a path
// such as /opt/x is not absolute, and a file has no Unix mode. A test that
// writes such a path or checks such a mode only needs this package to run on
// Windows too.
//
// Only tests import this package.
package hosttest

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Path returns the absolute Unix path p as an absolute path of the host. On
// Windows, it is the path on the drive C, with backslashes: /opt/x gives
// C:\opt\x. The file does not have to exist.
func Path(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	return "C:" + filepath.FromSlash(p)
}

// CheckMode checks the permission bits of a file or a folder. Windows has no
// such bits: an access control list protects the files of the user there. Go
// gives 0777 for each folder, and 0666 or 0444 for each file. So on Windows,
// CheckMode only checks that the owner can write the file when want says so.
func CheckMode(t testing.TB, path string, want fs.FileMode) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Error(err)
		return
	}
	got := fi.Mode().Perm()
	if want = hostMode(runtime.GOOS, fi.IsDir(), want); got != want {
		t.Errorf("mode of %s: %v, want %v", path, got, want)
	}
}

// hostMode returns the permission bits that Go gives on the system goos for
// a file or a folder with the Unix mode want.
func hostMode(goos string, dir bool, want fs.FileMode) fs.FileMode {
	switch {
	case goos != "windows":
		return want
	case dir:
		return 0o777
	case want&0o200 == 0:
		return 0o444
	}
	return 0o666
}
