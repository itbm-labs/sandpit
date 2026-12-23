package vmm

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// TestPrepareDirsLinks checks that the helper does not follow links that
// an earlier helper put in the runtime folder: it replaces them with new
// folders, and the targets keep their files.
func TestPrepareDirsLinks(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("prepareDirs gives the guest folder to guest root")
	}
	base := t.TempDir()
	run := filepath.Join(base, "run")
	victim := filepath.Join(base, "victim")
	if err := os.MkdirAll(filepath.Join(victim, "keep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "file"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(run, 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{vmmconf.RunscDir, vmmconf.BundleDir, vmmconf.RootfsDir, vmmconf.GuestDir}
	for _, n := range names {
		if err := os.Symlink(victim, filepath.Join(run, n)); err != nil {
			t.Fatal(err)
		}
	}
	c := testConfig(false)
	c.RuntimeDir = run
	c.Plan = userns.Plan{}
	root, err := os.OpenRoot(run)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h := &helper{cfg: c, root: root}
	if err := h.prepareDirs(); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		var st unix.Stat_t
		if err := unix.Lstat(filepath.Join(run, n), &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
			t.Errorf("%s is not a new folder: %v", n, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(victim, "file")); err != nil || string(data) != "original" {
		t.Errorf("prepareDirs changed the target of a link: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(victim, "keep")); err != nil {
		t.Errorf("prepareDirs removed a folder in the target of a link: %v", err)
	}
}
