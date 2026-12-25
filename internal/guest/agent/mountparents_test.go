//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestOwnParents(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("only root can change the owner of a file")
	}
	root := sysRoot(t.TempDir())
	mk := func(p string, uid int) {
		t.Helper()
		if err := os.MkdirAll(root.path(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Lchown(root.path(p), uid, uid); err != nil {
			t.Fatal(err)
		}
	}
	owner := func(p string) int {
		t.Helper()
		fi, err := os.Lstat(root.path(p))
		if err != nil {
			t.Fatal(err)
		}
		return int(fi.Sys().(*syscall.Stat_t).Uid)
	}
	mk("/home/agent", 1234)
	mk("/home/agent/go", 0)
	mk("/home/agent/go/pkg", 77)
	mk("/home/agent/go/pkg/mod", 0)
	mk("/home/agent/go/pkg/mod/cache", 0)
	mk("/home/agent/go/pkg/mod/cache/download", 0)
	mk("/usr/local/cargo", 0)
	mk("/usr/local/cargo/registry", 0)
	mk("/outside/sub", 0)
	if err := os.Symlink(root.path("/outside"), root.path("/home/agent/link")); err != nil {
		t.Fatal(err)
	}

	if err := root.ownParents("/home/agent", "/home/agent/go/pkg/mod/cache/download", 1234, 1234); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]int{
		"/home/agent/go":                        1234,
		"/home/agent/go/pkg":                    77, // the owner is not root
		"/home/agent/go/pkg/mod":                1234,
		"/home/agent/go/pkg/mod/cache":          1234,
		"/home/agent/go/pkg/mod/cache/download": 0, // the mount
	} {
		if got := owner(p); got != want {
			t.Errorf("the owner of %s is %d, want %d", p, got, want)
		}
	}
	// A path that is not in the home folder, and a folder that is not there.
	for _, p := range []string{"/usr/local/cargo/registry", "/home/agent/no/such/folder", "/home/agent2/x/y", "/home/agent"} {
		if err := root.ownParents("/home/agent", p, 1234, 1234); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if owner("/usr/local/cargo") != 0 {
		t.Error("the owner of a folder outside the home folder changed")
	}
	// A link to a folder outside the home folder.
	_ = root.ownParents("/home/agent", "/home/agent/link/sub/mount", 1234, 1234)
	if owner("/outside") != 0 || owner(filepath.Join("/outside", "sub")) != 0 {
		t.Error("the owner of a folder behind a symbolic link changed")
	}
}
