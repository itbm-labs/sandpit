package microvm

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
)

func TestDiskFile(t *testing.T) {
	d := testDriver(t)
	var mover backend.DiskMover = d
	got, err := mover.DiskFile(testID)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(d.opts.Paths.SandboxDataDir(testID), diskFile); got != want {
		t.Errorf("DiskFile = %q, want %q", got, want)
	}
	for _, id := range []string{"", "../x", "0123456789AB", "0123456789ab/..", "0123456789a"} {
		if p, err := d.DiskFile(id); err == nil {
			t.Errorf("DiskFile(%q) = %q, want an error", id, p)
		}
	}
}

// TestPrepareKeepsMovedDisk checks that Prepare keeps the disk image that
// a move import wrote at DiskFile, with its size and its data.
func TestPrepareKeepsMovedDisk(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	p, err := d.DiskFile(spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("moved"), 1000)
	img := make([]byte, 64<<10)
	copy(img[4096:], data)
	if err := os.WriteFile(p, img, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Prepare(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, img) {
		t.Errorf("Prepare changed the moved disk image: %d bytes", len(got))
	}
}
