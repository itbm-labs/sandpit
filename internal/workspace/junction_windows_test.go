package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// TestWindowsGitJunction checks that Inspect and the search follow a .git
// entry that is a junction, as Git does.
func TestWindowsGitJunction(t *testing.T) {
	base, err := realpath.Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, ws := filepath.Join(base, "store"), filepath.Join(base, "ws")
	for _, d := range []string{ws, filepath.Join(store, "objects"), filepath.Join(store, "refs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(store, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(ws, ".git"), store).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	info, err := Inspect(ws)
	if err != nil || info.GitDir != store {
		t.Errorf("Inspect: Git directory %q, %v, want %q", info.GitDir, err, store)
	}
	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ents, err := os.ReadDir(ws)
	if err != nil || len(ents) != 1 {
		t.Fatalf("entries %v, %v", ents, err)
	}
	if got, ok := dotGitTarget(root, ".git", ws, ents[0]); !ok || got != store {
		t.Errorf("dotGitTarget = %q, %v, want %q", got, ok, store)
	}
}
