//go:build unix

package cli

import (
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// A helper that lost its runtime folder still holds the lock of the data
// folder.
func TestUninstallLockedSandbox(t *testing.T) {
	h := newHarness(t)
	installed(t, h)
	lock, err := vmmconf.LockData(h.paths.SandboxDataDir("aaaaaaaaaaaa"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if lock.Unsupported != nil {
		t.Skip("the file system has no locks: ", lock.Unsupported)
	}
	if code := h.run("uninstall", "-f"); code != exitSandpit || !strings.Contains(h.errs(), "that run (aaaaaaaaaaaa)") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	if !exists(h.paths.SettingsFile()) || !exists(h.paths.SandboxDataDir("aaaaaaaaaaaa")) {
		t.Error("it removed files")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "uninstall", "-f")
	if exists(h.paths.DataDir) {
		t.Error("the data folder stays")
	}
}
