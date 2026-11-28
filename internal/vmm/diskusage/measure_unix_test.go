//go:build unix

package diskusage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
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
