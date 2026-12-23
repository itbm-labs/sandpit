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

// TestMakeDrivers checks the backends of Linux: gVisor, and libkrun as a
// driver that starts a sandbox from a base disk and makes base disks.
func TestMakeDrivers(t *testing.T) {
	p := testPaths(t)
	drivers, err := makeDrivers(p, config.Defaults, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if len(drivers) != 2 || drivers["gvisor"] == nil || drivers["libkrun"] == nil {
		t.Fatalf("drivers %v", drivers)
	}
	k := drivers["libkrun"]
	if k.Name() != "libkrun" {
		t.Errorf("name %q", k.Name())
	}
	if di, ok := k.(backend.DiskImager); !ok || !di.UsesBaseDisk() {
		t.Error("libkrun is not a DiskImager")
	}
	if dl, ok := k.(backend.DeviceDiskLimit); !ok || !dl.DeviceDiskLimit() {
		t.Error("libkrun is not a DeviceDiskLimit driver")
	}
	if _, ok := k.(templates.DiskBuilder); !ok {
		t.Error("libkrun is not a DiskBuilder")
	}
	if _, ok := drivers["gvisor"].(backend.DiskImager); ok {
		t.Error("gvisor is a DiskImager")
	}
	// The gVisor driver unpacks the templates, also when the default
	// backend is libkrun: the libkrun driver unpacks no layers.
	if u := unpacker(drivers); u != drivers["gvisor"] {
		t.Errorf("unpacker %T", u)
	}
	if err := k.UnpackLayers(context.Background(), nil, t.TempDir()); err == nil {
		t.Error("the libkrun driver unpacked layers")
	}
}

// TestUnpacker checks the choice of the template unpacker with no gVisor
// driver.
func TestUnpacker(t *testing.T) {
	disk := diskOnly{}
	if _, ok := unpacker(map[string]backend.Driver{"libkrun": disk}).(noUnpacker); !ok {
		t.Error("a driver with a base disk is the unpacker")
	}
	other := rootfsOnly{}
	if u := unpacker(map[string]backend.Driver{"libkrun": disk, "other": other}); u != backend.Driver(other) {
		t.Errorf("unpacker %T, want the driver with a root file system", u)
	}
	err := noUnpacker{}.UnpackLayers(context.Background(), nil, "")
	if err != errNoBackend {
		t.Errorf("noUnpacker error %v", err)
	}
}

// rootfsOnly is a driver that starts from a root file system.
type rootfsOnly struct{ backend.Driver }

// diskOnly is a driver that starts from a base disk.
type diskOnly struct{ backend.Driver }

func (diskOnly) UsesBaseDisk() bool { return true }

// TestReleaseLibDir checks the search for the files of the libkrun backend
// next to the daemon binary.
func TestReleaseLibDir(t *testing.T) {
	put := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, releaseLibName), []byte("lib"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()

	// No files: the driver uses /usr/lib/sandpit.
	if got := releaseLibDir(filepath.Join(root, "none", "sandpitd")); got != "" {
		t.Errorf("no files: %q", got)
	}

	// The release archive: lib/sandpit next to the binaries.
	archive := filepath.Join(root, "archive")
	put(filepath.Join(archive, "lib", "sandpit"))
	if got := releaseLibDir(filepath.Join(archive, "sandpitd")); got != filepath.Join(archive, "lib", "sandpit") {
		t.Errorf("archive: %q", got)
	}

	// An install in a prefix: <prefix>/bin and <prefix>/lib/sandpit.
	prefix := filepath.Join(root, "prefix")
	put(filepath.Join(prefix, "lib", "sandpit"))
	if got := releaseLibDir(filepath.Join(prefix, "bin", "sandpitd")); got != filepath.Join(prefix, "lib", "sandpit") {
		t.Errorf("prefix: %q", got)
	}

	// LIBDIR equal to BINDIR wins over the other folders.
	same := filepath.Join(prefix, "bin")
	put(same)
	if got := releaseLibDir(filepath.Join(same, "sandpitd")); got != same {
		t.Errorf("same folder: %q", got)
	}

	// A folder in place of the library is not a library.
	odd := filepath.Join(root, "odd")
	if err := os.MkdirAll(filepath.Join(odd, releaseLibName), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := releaseLibDir(filepath.Join(odd, "sandpitd")); got != "" {
		t.Errorf("folder in place of the library: %q", got)
	}
}
