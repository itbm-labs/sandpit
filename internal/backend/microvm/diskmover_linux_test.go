package microvm

import (
	"bytes"
	"context"
	"io"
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

// TestPrepareKeepsMovedDisk checks that Prepare keeps the data of the disk
// image that a move import wrote at DiskFile. Prepare only adds free space
// up to the disk limit.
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
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got := make([]byte, 2*len(img))
	if _, err := io.ReadFull(f, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, append(img, make([]byte, len(img))...)) {
		t.Error("Prepare changed the data of the moved disk image")
	}
	if fi, _ := f.Stat(); fi.Size() != spec.Resources.DiskBytes {
		t.Errorf("the disk has %d bytes, not the disk limit", fi.Size())
	}
}
