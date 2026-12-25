package overlay

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestStack compares ReadDirNames with a real overlay mount of the same
// folders.
func TestStack(t *testing.T) {
	if mode := os.Getenv(childEnv); mode != "" {
		stackCases(t, mode != modeTrusted)
		return
	}
	for _, mode := range []string{modeTrusted, modeUserXattr} {
		t.Run(mode, func(t *testing.T) {
			if os.Geteuid() != 0 {
				t.Skip("this mode needs root (CAP_SYS_ADMIN)")
			}
			runChild(t, "TestStack", mode)
		})
	}
}

func stackCases(t *testing.T, userXattr bool) {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Skipf("make the mounts private: %v", err)
	}
	base := t.TempDir()
	low, mid, top := filepath.Join(base, "low"), filepath.Join(base, "mid"), filepath.Join(base, "top")
	dir := func(p ...string) { t.Helper(); must(t, os.MkdirAll(filepath.Join(p...), 0o755)) }
	file := func(p ...string) { t.Helper(); must(t, os.WriteFile(filepath.Join(p...), nil, 0o644)) }
	link := func(target string, p ...string) { t.Helper(); must(t, os.Symlink(target, filepath.Join(p...))) }
	gone := func(p ...string) { t.Helper(); must(t, unix.Mknod(filepath.Join(p...), unix.S_IFCHR, 0)) }
	opaque := func(p ...string) {
		t.Helper()
		must(t, unix.Setxattr(filepath.Join(p...), xattrPrefix(userXattr)+xattrOpaque, []byte("y"), 0))
	}

	dir(low, "skills/one/x")
	dir(low, "skills/two")
	dir(low, "skills/three")
	dir(low, "opaque/a")
	dir(low, "gone/a")
	dir(low, "becomes-file/a")
	file(low, "becomes-dir")
	dir(low, "deep/er/most")
	link("/skills", low, "abs")
	link("../../../skills/../skills", low, "up")
	link("loop", low, "loop")
	link("nothing", low, "dangling")
	link("deep/er", low, "to-deep")
	dir(low, "real")
	link("real", low, "changed")

	dir(mid, "skills/two/new")
	gone(mid, "skills", "one")
	dir(mid, "skills/four")
	dir(mid, "opaque/b")
	opaque(mid, "opaque")
	gone(mid, "gone")
	file(mid, "becomes-file")
	dir(mid, "becomes-dir/in")
	dir(mid, "deep/er")

	dir(top, "skills")
	gone(top, "skills", "four")
	file(top, "skills", "five")
	dir(top, "opaque/c")
	dir(top, "deep/er/new")
	dir(top, "changed/now")
	link("opaque", top, "late")
	must(t, unix.Mkfifo(filepath.Join(top, "fifo"), 0o644))

	merged := filepath.Join(base, "merged")
	dir(merged)
	// A read-only mount needs no upper layer.
	opts := "lowerdir=" + top + ":" + mid + ":" + low
	if userXattr {
		opts += ",userxattr"
	}
	must(t, unix.Mount("overlay", merged, "overlay", unix.MS_RDONLY, opts))
	defer unix.Unmount(merged, 0)

	s, err := OpenStack([]string{low, mid, top})
	must(t, err)
	defer s.Close()
	for _, p := range []string{"/", "skills", "/skills/two", "/skills/one", "opaque", "/gone", "becomes-file", "becomes-file/a", "becomes-dir", "deep/er",
		"/deep/er/most", "to-deep", "real", "changed", "late", "late/../skills", "none", "skills/five", "fifo", "deep/none/x", "./skills//"} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			got, err := s.ReadDirNames(p, 100)
			want, werr := readRealDir(filepath.Join(merged, p))
			slices.Sort(got)
			if !slices.Equal(got, want) || (err == nil) != (werr == nil) || errors.Is(err, fs.ErrNotExist) != errors.Is(werr, fs.ErrNotExist) {
				t.Errorf("%s: %v, %v; want %v, %v", p, got, err, want, werr)
			}
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the read waits", p)
		}
	}
	// The kernel resolves these links from the root of the host.
	for _, p := range []string{"abs", "up", "/../../skills", "abs/two/../../abs"} {
		got, err := s.ReadDirNames(p, 100)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, []string{"five", "three", "two"}) {
			t.Errorf("%s: %v, %v", p, got, err)
		}
	}
	if _, err := s.ReadDirNames("loop", 100); !errors.Is(err, syscall.ELOOP) {
		t.Errorf("a link to itself: %v", err)
	}
	if _, err := s.ReadDirNames("dangling", 100); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a link to nothing: %v", err)
	}
	if got, err := s.ReadDirNames("skills", 2); err != nil || len(got) > 2 {
		t.Errorf("with a limit: %v, %v", got, err)
	}
	if _, err := OpenStack([]string{low, filepath.Join(base, "missing")}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing folder: %v", err)
	}
}

// readRealDir reads a folder, but does not open a FIFO.
func readRealDir(p string) ([]string, error) {
	if fi, err := os.Stat(p); err != nil {
		return nil, err
	} else if !fi.IsDir() {
		return nil, syscall.ENOTDIR
	}
	ents, err := os.ReadDir(p)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out, err
}
