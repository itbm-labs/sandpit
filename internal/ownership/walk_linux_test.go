package ownership

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The tests of Walk run as root with no user namespace: ID 0 is the user, and
// all other IDs are subordinate IDs.

const guestRoot = 100000

func needRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("this test needs root")
	}
}

func write(t *testing.T, p string, uid int, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	own(t, p, uid, mode)
}

func mkdir(t *testing.T, p string, uid int, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	own(t, p, uid, mode)
}

func own(t *testing.T, p string, uid int, mode fs.FileMode) {
	t.Helper()
	if err := os.Lchown(p, uid, uid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func uidOf(t *testing.T, p string) int {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return int(fi.Sys().(*syscall.Stat_t).Uid)
}

func walk(t *testing.T, o Options, paths ...string) Report {
	t.Helper()
	return Walk(context.Background(), paths, IDs{Root: guestRoot}, o)
}

func TestWalk(t *testing.T) {
	needRoot(t)
	top := t.TempDir()
	ws, out := filepath.Join(top, "ws"), filepath.Join(top, "out")
	mkdir(t, ws, 0, 0o755)
	mkdir(t, out, guestRoot, 0o700)
	write(t, filepath.Join(out, "secret"), guestRoot, 0o600)
	write(t, filepath.Join(ws, "mine"), 0, 0o644)
	write(t, filepath.Join(ws, "a/b/deep"), guestRoot, fs.ModeSetuid|0o755)
	mkdir(t, filepath.Join(ws, "rootdir/sub"), guestRoot, 0o700)
	own(t, filepath.Join(ws, "rootdir"), guestRoot, 0)
	write(t, filepath.Join(ws, "db/data"), guestRoot+998, 0o600)
	own(t, filepath.Join(ws, "db"), guestRoot+998, 0o700)
	write(t, filepath.Join(ws, "keep/x"), guestRoot, 0o600)
	// The links of the sandbox: to a folder outside, and to a file.
	for name, target := range map[string]string{"link": out, "rootdir/link": filepath.Join(out, "secret"), "up": ".."} {
		p := filepath.Join(ws, name)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		if err := os.Lchown(p, guestRoot, guestRoot); err != nil {
			t.Fatal(err)
		}
	}

	rootFiles := []string{"a/b/deep", "link", "rootdir", "rootdir/link", "rootdir/sub", "up"}
	o := Options{RootOnly: true, DryRun: true, Skip: []string{filepath.Join(ws, "keep")}}
	dry := walk(t, o, ws)
	if dry.Given != len(rootFiles) || uidOf(t, filepath.Join(ws, "rootdir")) != guestRoot {
		t.Fatalf("dry run: %+v", dry)
	}
	o.DryRun = false
	rep := walk(t, o, ws)
	if rep.Given != len(rootFiles) || rep.Root != rep.Given || rep.Other != 2 || rep.Failed != 0 || rep.Incomplete {
		t.Fatalf("report %+v", rep)
	}
	var want []string
	for _, p := range []string{"a/b/deep", "link", "rootdir", "up"} {
		want = append(want, filepath.Join(ws, p))
	}
	slices.Sort(rep.GivenPaths)
	if !slices.Equal(rep.GivenPaths, want) || !slices.Equal(rep.OtherPaths, []string{filepath.Join(ws, "db")}) {
		t.Errorf("paths %q and %q", rep.GivenPaths, rep.OtherPaths)
	}
	for _, p := range rootFiles {
		if u := uidOf(t, filepath.Join(ws, p)); u != 0 {
			t.Errorf("%s belongs to %d", p, u)
		}
	}
	if fi, err := os.Stat(filepath.Join(ws, "a/b/deep")); err != nil || fi.Mode()&fs.ModeSetuid != 0 {
		t.Errorf("the set-user-ID bit stays: %v %v", fi.Mode(), err)
	}
	for _, p := range []string{filepath.Join(out, "secret"), out, filepath.Join(ws, "keep/x")} {
		if u := uidOf(t, p); u != guestRoot {
			t.Errorf("%s belongs to %d", p, u)
		}
	}
	if u := uidOf(t, filepath.Join(ws, "db/data")); u != guestRoot+998 {
		t.Errorf("the database file belongs to %d", u)
	}

	// All IDs, and one path that is a file.
	rep = walk(t, Options{}, filepath.Join(ws, "db"), filepath.Join(ws, "keep/x"), filepath.Join(ws, "none"))
	if rep.Given != 3 || rep.Root != 1 || !rep.Incomplete || rep.Error == "" {
		t.Fatalf("report %+v", rep)
	}
	if u := uidOf(t, filepath.Join(ws, "db/data")); u != 0 {
		t.Errorf("the database file belongs to %d", u)
	}
}

// Since leaves the older files alone: they are of another program.
func TestWalkSince(t *testing.T) {
	needRoot(t)
	ws := t.TempDir()
	write(t, filepath.Join(ws, "old"), guestRoot, 0o600)
	time.Sleep(50 * time.Millisecond)
	since := time.Now()
	time.Sleep(50 * time.Millisecond)
	write(t, filepath.Join(ws, "new"), guestRoot, 0o600)
	rep := walk(t, Options{Since: since}, ws)
	if rep.Given != 1 || uidOf(t, filepath.Join(ws, "new")) != 0 || uidOf(t, filepath.Join(ws, "old")) != guestRoot {
		t.Fatalf("report %+v", rep)
	}
}

// A mount below the path is another file system of the user.
func TestWalkMount(t *testing.T) {
	needRoot(t)
	ws, other := t.TempDir(), t.TempDir()
	mnt := filepath.Join(ws, "mnt")
	mkdir(t, mnt, 0, 0o755)
	write(t, filepath.Join(other, "x"), guestRoot, 0o600)
	if err := unix.Mount(other, mnt, "", unix.MS_BIND, ""); err != nil {
		t.Skipf("cannot mount: %v", err)
	}
	defer unix.Unmount(mnt, unix.MNT_DETACH)
	if rep := walk(t, Options{}, ws); rep.Given != 0 || rep.Incomplete {
		t.Fatalf("report %+v", rep)
	}
}

// The sandbox can make very deep folders and move folders during the walk.
func TestWalkLimits(t *testing.T) {
	needRoot(t)
	ws := t.TempDir()
	fd, err := unix.Open(ws, unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	for range maxDepth + 10 {
		if err := unix.Mkdirat(fd, "d", 0o755); err != nil {
			t.Fatal(err)
		}
		next, err := unix.Openat(fd, "d", unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.Fchown(next, guestRoot, guestRoot); err != nil {
			t.Fatal(err)
		}
		unix.Close(fd)
		fd = next
	}
	unix.Close(fd)
	rep := walk(t, Options{}, ws)
	if rep.Given != maxDepth || !rep.Incomplete || len(rep.GivenPaths) != 1 {
		t.Fatalf("given %d, incomplete %v, %d paths", rep.Given, rep.Incomplete, len(rep.GivenPaths))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	many := t.TempDir()
	for i := range 600 {
		write(t, filepath.Join(many, string(rune('a'+i%26))+time.Duration(i).String()), guestRoot, 0o600)
	}
	if rep := Walk(ctx, []string{many}, IDs{Root: guestRoot}, Options{}); !rep.Incomplete || rep.Given >= 600 {
		t.Fatalf("report of a canceled walk %+v", rep)
	}
}
