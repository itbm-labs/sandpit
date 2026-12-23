package microvm

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// TestResetRoot checks the root reset of a recreate: the marker refuses
// an export and a move, the next start asks stage 0 for the reset, and the
// start after it does not.
func TestResetRoot(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeSandbox)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	ctx := context.Background()
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(spec.DataDir, diskFile)
	before, err := os.ReadFile(disk)
	if err != nil {
		t.Fatal(err)
	}

	if err := d.ResetRoot(ctx, testID); err != nil {
		t.Fatal(err)
	}
	if reset, err := resetPending(spec.DataDir); err != nil || !reset {
		t.Fatalf("resetPending = %v, %v", reset, err)
	}
	// The disk image stays.
	if after, err := os.ReadFile(disk); err != nil || len(after) != len(before) {
		t.Errorf("the disk image after ResetRoot: %d bytes, %v", len(after), err)
	}
	if _, err := d.DiskFile(testID); !errors.Is(err, errResetPending) {
		t.Errorf("DiskFile with a pending reset: %v", err)
	}
	if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{}, io.Discard); !errors.Is(err, errResetPending) {
		t.Errorf("ExportChanges with a pending reset: %v", err)
	}

	// The next start asks for the reset, and removes the marker.
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	bootDir := filepath.Join(spec.DataDir, vmmconf.GuestFilesDir)
	if boot, _ := readBootShare(t, bootDir); !boot.ResetRoot {
		t.Error("the first start after ResetRoot does not reset the root file system")
	}
	if reset, err := resetPending(spec.DataDir); err != nil || reset {
		t.Errorf("the marker after the start: %v, %v", reset, err)
	}
	if err := d.ResetRoot(ctx, testID); err == nil {
		t.Error("ResetRoot of a running sandbox worked")
	}
	if err := d.Stop(ctx, testID, 5*time.Second); err != nil {
		t.Fatal(err)
	}

	// The start after it keeps the root file system.
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if boot, _ := readBootShare(t, bootDir); boot.ResetRoot {
		t.Error("a second start resets the root file system again")
	}
	if err := d.Stop(ctx, testID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DiskFile(testID); err != nil {
		t.Errorf("DiskFile after the reset: %v", err)
	}
}

// TestResetPending checks that only a regular file is the marker.
func TestResetPending(t *testing.T) {
	data := t.TempDir()
	if reset, err := resetPending(data); err != nil || reset {
		t.Fatalf("no marker: %v, %v", reset, err)
	}
	if err := clearReset(data); err != nil {
		t.Errorf("clearReset with no marker: %v", err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(data, resetRootFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := resetPending(data); err == nil {
		t.Error("a symbolic link is a marker")
	}
	if err := clearReset(data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("clearReset removed the target of the link: %v", err)
	}
	if err := os.Mkdir(filepath.Join(data, resetRootFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := resetPending(data); err == nil {
		t.Error("a folder is a marker")
	}
}
