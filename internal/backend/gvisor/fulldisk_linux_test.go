package gvisor

import (
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/internal/diskspace"
)

// A full disk is not a wrong file system: the user must not move the data
// folder for it.
func TestOverlayProblem(t *testing.T) {
	const other = "put the Sandpit data folder on a local file system"
	dir := t.TempDir()
	if free, err := diskspace.Free(dir); err != nil || free < diskspace.FullBytes {
		t.Skipf("the test needs free disk space: %d bytes, %v", free, err)
	}
	full := "write /d/lower/file: " + syscall.ENOSPC.Error()
	// With free space, the text comes from another limit of the host.
	if got := overlayProblem(full, dir, false); !strings.Contains(got, other) || strings.Contains(got, diskspace.Message) {
		t.Errorf("with free disk space: %q", got)
	}
	freeSpace = func(string) (int64, error) { return 4096, nil }
	t.Cleanup(func() { freeSpace = diskspace.Free })
	if got := overlayProblem(full, dir, false); strings.Contains(got, other) || !strings.HasPrefix(got, diskspace.Message) {
		t.Errorf("with a full disk: %q", got)
	}
	if got := overlayProblem("mount: invalid argument", dir, true); !strings.Contains(got, other) || !strings.Contains(got, "Linux 5.11") {
		t.Errorf("another error on a full disk: %q", got)
	}
}
