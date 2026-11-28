//go:build unix

package diskusage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func write(t *testing.T, p string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMeasure(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a"), 1<<20)
	if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "sub", "c"), 1<<20)
	if err := os.Symlink("/", filepath.Join(dir, "root-link")); err != nil {
		t.Fatal(err)
	}
	n, denied, err := Measure(context.Background(), dir)
	if err != nil || denied {
		t.Fatalf("Measure = %d, %v, %v", n, denied, err)
	}
	// Two files of 1 MiB: the hard link counts one time, and the link to
	// / is not followed. File systems use a little more for folders.
	if n < 2<<20 || n > 3<<20 {
		t.Errorf("Measure = %d, want about 2 MiB", n)
	}

	if n, denied, err := Measure(context.Background(), filepath.Join(dir, "none")); err != nil || denied || n != 0 {
		t.Errorf("Measure of a missing folder = %d, %v, %v", n, denied, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range checkEvery + 10 {
		write(t, filepath.Join(dir, "many", strconv.Itoa(i)), 0)
	}
	if _, _, err := Measure(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Errorf("Measure with a cancelled context: %v", err)
	}
}

// TestMeasureDenied checks that Measure tells about a folder that it
// cannot read. Root can read all folders, so the test needs a user
// without root.
func TestMeasureDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a folder with mode 0")
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "open", "a"), 1<<20)
	hidden := filepath.Join(dir, "hidden")
	write(t, filepath.Join(hidden, "b"), 1<<20)
	if err := os.Chmod(hidden, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hidden, 0o700) })
	n, denied, err := Measure(context.Background(), dir)
	if err != nil || !denied {
		t.Fatalf("Measure = %d, %v, %v; want denied", n, denied, err)
	}
	if n < 1<<20 || n >= 2<<20 {
		t.Errorf("Measure = %d, want the readable 1 MiB only", n)
	}
}

// TestMeasureSwappedFolder checks that Measure does not follow a folder
// that the guest swaps for a symbolic link during the walk: the walk must
// stay in the tree.
func TestMeasureSwappedFolder(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "disk")
	outside := filepath.Join(base, "outside")
	const big = 8 << 20
	write(t, filepath.Join(outside, "big"), big)
	a := filepath.Join(dir, "zzz")
	if err := os.MkdirAll(a, 0o755); err != nil {
		t.Fatal(err)
	}
	// Many entries, so that the walk of dir takes a moment after it read
	// the entry of zzz.
	for i := range 2000 {
		write(t, filepath.Join(dir, "f"+strconv.Itoa(i)), 0)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Rename(a, a+".d")
			_ = os.Symlink(outside, a)
			_ = os.Remove(a)
			_ = os.Rename(a+".d", a)
		}
	}()
	var most int64
	for range 200 {
		n, _, err := Measure(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		most = max(most, n)
	}
	close(stop)
	<-done
	if most >= big {
		t.Fatalf("Measure = %d bytes: it followed the link to the folder outside the tree", most)
	}
}

// TestMeasureRootLink checks that Measure does not follow a link that is
// the folder itself.
func TestMeasureRootLink(t *testing.T) {
	base := t.TempDir()
	write(t, filepath.Join(base, "target", "a"), 1<<20)
	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "target"), link); err != nil {
		t.Fatal(err)
	}
	n, _, err := Measure(context.Background(), link)
	if err != nil || n >= 1<<20 {
		t.Fatalf("Measure of a link = %d, %v; want the link only", n, err)
	}
}

// TestMeasureDeep checks a tree deeper than a path can be.
func TestMeasureDeep(t *testing.T) {
	dir := t.TempDir()
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.Repeat("d", 200)
	for range 40 { // 40 levels of 200 bytes: more than PATH_MAX
		if err := unix.Mkdirat(fd, name, 0o700); err != nil {
			t.Fatal(err)
		}
		sub, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		unix.Close(fd)
		if err != nil {
			t.Fatal(err)
		}
		fd = sub
	}
	f, err := unix.Openat(fd, "f", unix.O_CREAT|unix.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Write(f, make([]byte, 1<<20)); err != nil {
		t.Fatal(err)
	}
	unix.Close(f)
	unix.Close(fd)
	t.Cleanup(func() { removeDeep(dir) })
	n, denied, err := Measure(context.Background(), dir)
	if err != nil || denied || n < 1<<20 {
		t.Fatalf("Measure of a deep tree = %d, %v, %v; want the 1 MiB file at the bottom", n, denied, err)
	}
}

// removeDeep removes a tree whose paths are too long for os.RemoveAll.
func removeDeep(dir string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	_ = root.RemoveAll(strings.Repeat("d", 200))
}
