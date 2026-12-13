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

// TestMeasureWindows checks the walk on Windows: a hard link counts one
// time, a symbolic link is not followed, and a missing path uses no space.
func TestMeasureWindows(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "tree")
	outside := filepath.Join(base, "outside")
	write(t, filepath.Join(outside, "big"), 8<<20)
	write(t, filepath.Join(dir, "a"), 1<<20)
	if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "sub", "c"), 1<<20)
	if err := os.Symlink(outside, filepath.Join(dir, "outside-link")); err != nil {
		t.Logf("no symbolic link (needs developer mode): %v", err)
	}
	n, denied, err := Measure(context.Background(), dir)
	if err != nil || denied {
		t.Fatalf("Measure = %d, %v, %v", n, denied, err)
	}
	// Two files of 1 MiB: the hard link counts one time, and the link to
	// the folder with 8 MiB is not followed.
	if n < 2<<20 || n > 3<<20 {
		t.Errorf("Measure = %d, want about 2 MiB", n)
	}

	// One file: its allocated bytes.
	if n, denied, err := Measure(context.Background(), filepath.Join(dir, "sub", "c")); err != nil || denied || n < 1<<20 || n > 2<<20 {
		t.Errorf("Measure of one file = %d, %v, %v", n, denied, err)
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
