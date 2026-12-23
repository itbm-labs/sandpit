package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// TestMakeDrivers checks the backend of macOS: vz, a driver that starts a
// sandbox from a base disk and makes base disks.
func TestMakeDrivers(t *testing.T) {
	p := testPaths(t)
	drivers, err := makeDrivers(p, config.Defaults, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if len(drivers) != 1 || drivers["vz"] == nil {
		t.Fatalf("drivers %v", drivers)
	}
	v := drivers["vz"]
	if v.Name() != "vz" {
		t.Errorf("name %q", v.Name())
	}
	if di, ok := v.(backend.DiskImager); !ok || !di.UsesBaseDisk() {
		t.Error("vz is not a DiskImager")
	}
	if dl, ok := v.(backend.DeviceDiskLimit); !ok || !dl.DeviceDiskLimit() {
		t.Error("vz is not a DeviceDiskLimit driver")
	}
	if _, ok := v.(templates.DiskBuilder); !ok {
		t.Error("vz is not a DiskBuilder")
	}
	// No driver unpacks layers on the host.
	u := unpacker(drivers)
	if _, ok := u.(noUnpacker); !ok {
		t.Errorf("unpacker %T", u)
	}
	if err := u.UnpackLayers(context.Background(), nil, t.TempDir()); err != errNoBackend {
		t.Errorf("unpack: %v", err)
	}
}

// TestReleaseLibDir checks the search for the files of the vz backend
// next to the daemon binary.
func TestReleaseLibDir(t *testing.T) {
	put := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, releaseLibName), []byte("kernel"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	if got := releaseLibDir(filepath.Join(root, "none", "sandpitd")); got != "" {
		t.Errorf("no files: %q", got)
	}
	archive := filepath.Join(root, "archive")
	put(filepath.Join(archive, "lib", "sandpit"))
	if got := releaseLibDir(filepath.Join(archive, "sandpitd")); got != filepath.Join(archive, "lib", "sandpit") {
		t.Errorf("archive: %q", got)
	}
	prefix := filepath.Join(root, "prefix")
	put(filepath.Join(prefix, "lib", "sandpit"))
	if got := releaseLibDir(filepath.Join(prefix, "bin", "sandpitd")); got != filepath.Join(prefix, "lib", "sandpit") {
		t.Errorf("prefix: %q", got)
	}
	odd := filepath.Join(root, "odd")
	if err := os.MkdirAll(filepath.Join(odd, releaseLibName), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := releaseLibDir(filepath.Join(odd, "sandpitd")); got != "" {
		t.Errorf("folder in place of the kernel: %q", got)
	}
}
