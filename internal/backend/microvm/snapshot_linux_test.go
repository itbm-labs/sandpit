package microvm

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
)

func TestSnapshotAndPlace(t *testing.T) {
	d := testDriver(t)
	ctx := t.Context()
	disk, err := d.DiskFile(testID)
	if err != nil {
		t.Fatal(err)
	}
	set := func(text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(disk), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(disk, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	text := func(p string) string {
		t.Helper()
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	dir := t.TempDir()
	snap, staged, old := filepath.Join(dir, "snap"), filepath.Join(dir, "staged"), filepath.Join(dir, "old")
	if _, err := d.SnapshotDisk(ctx, testID, snap, backend.SnapshotOptions{}); err == nil {
		t.Error("a snapshot with no disk gives no error")
	}
	set("first")
	resumed := false
	st, err := d.SnapshotDisk(ctx, testID, snap, backend.SnapshotOptions{Pause: func(context.Context) (func(), error) {
		set("pause")
		return func() { resumed = true }, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !resumed || st.Bytes <= 0 || text(filepath.Join(snap, diskFile)) != "pause" {
		t.Errorf("resumed %v, stats %+v, text %q", resumed, st, text(filepath.Join(snap, diskFile)))
	}
	if n, err := d.SnapshotUsage(ctx, dir); err != nil || n <= 0 {
		t.Errorf("SnapshotUsage = %d, %v", n, err)
	}
	set("second")
	if err := d.ResetRoot(ctx, testID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CopySnapshot(ctx, snap, staged, backend.SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	for range 2 { // The second call has nothing to do.
		if err := d.PlaceSnapshot(ctx, testID, staged, old); err != nil {
			t.Fatal(err)
		}
	}
	if text(disk) != "pause" || text(filepath.Join(old, diskFile)) != "second" {
		t.Errorf("the disk has %q, the old disk %q", text(disk), text(filepath.Join(old, diskFile)))
	}
	// The root reset was for the old disk.
	if reset, err := resetPending(filepath.Dir(disk)); err != nil || reset {
		t.Errorf("the root reset still waits: %v, %v", reset, err)
	}
	if err := d.RemoveSnapshot(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the snapshot is still there: %v", err)
	}
	if _, err := d.ExportSnapshot(ctx, testID, snap, backend.SnapshotReview, backend.ExportOptions{}, io.Discard); !errors.Is(err, backend.ErrNoSnapshotPart) {
		t.Errorf("the review overlay: %v", err)
	}
}

func TestCheckSnapshotDir(t *testing.T) {
	for _, bad := range []string{"", "/", "rel", "/a/../b"} {
		if err := checkSnapshotDir(bad); err == nil {
			t.Errorf("checkSnapshotDir(%q) gives no error", bad)
		}
	}
	if err := checkSnapshotDir("/a/b"); err != nil {
		t.Error(err)
	}
}
