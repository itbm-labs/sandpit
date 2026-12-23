package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// TestWindowsJunctionLink checks that Compare refuses a new link that goes
// through a junction of the host out of the workspace.
func TestWindowsJunctionLink(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(ws, "foo"), outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	d, err := Compare(context.Background(), []guestproto.ReviewEntry{
		{Path: "data", Type: guestproto.ReviewSymlink, Mode: 0o777, Link: "foo/config"},
	}, CompareOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changes) != 1 || d.Changes[0].Refused != refusedLinkVia {
		t.Errorf("changes %+v, want one refused link", d.Changes)
	}
}
