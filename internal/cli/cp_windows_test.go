package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// TestWindowsResolveDst checks that resolveDst finds the workspace of a
// sandbox behind a junction and with other letter case, and does not go
// through a junction in it.
func TestWindowsResolveDst(t *testing.T) {
	base, err := realpath.Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(base, "real", "ws")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{ws, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dev := filepath.Join(base, "dev")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", dev, filepath.Join(base, "real")).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(ws, "out"), outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	for _, p := range []string{
		filepath.Join(ws, "out", "x"),
		filepath.Join(dev, "ws", "out", "x"),
		filepath.Join(strings.ToUpper(ws), "out", "x"),
	} {
		d, err := resolveDst(p, []string{ws})
		if err != nil || !d.confined || !strings.EqualFold(d.base, ws) || d.rel != filepath.Join("out", "x") {
			t.Errorf("resolveDst(%q) = %+v, %v", p, d, err)
			continue
		}
		root, err := os.OpenRoot(d.base)
		if err != nil {
			t.Fatal(err)
		}
		if f, err := root.Create(d.rel); err == nil {
			f.Close()
			t.Errorf("%s: the root lets a write go through the junction", p)
		}
		root.Close()
	}
}
