package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
)

// TestSameWorkspaceLetterCase looks for the sandbox of a folder with another
// letter case, as "cd ~/projects/app" gives on a Mac for ~/Projects/app. A
// hard link stands for the second spelling on a disk that knows the letter
// case.
func TestSameWorkspaceLetterCase(t *testing.T) {
	dir := t.TempDir()
	upper, lower := filepath.Join(dir, "App"), filepath.Join(dir, "app")
	if err := os.WriteFile(upper, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lower); err != nil {
		if err := os.Link(upper, lower); err != nil {
			t.Skip(err)
		}
	}
	sb := &Sandbox{Mode: ModeDirect, Workspace: upper, Mounts: []backend.Mount{{Source: upper}}}
	if !sameWorkspace(sb, lower, lower) {
		t.Error("the sandbox of the folder is not found")
	}
	if sameWorkspace(sb, filepath.Join(dir, "api"), filepath.Join(dir, "api")) {
		t.Error("the sandbox of another folder is found")
	}
}
