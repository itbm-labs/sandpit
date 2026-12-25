package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/paths"
)

func TestMountsIn(t *testing.T) {
	const info = `22 28 0:21 / /proc rw - proc proc rw
30 28 0:5 / /home/u/.local/share/sandpit rw - ext4 /dev/sdb rw
31 28 0:5 / /home/u/.local/share/sandpit/volumes/a\040b rw - fuse x rw
32 28 0:5 / /home/u/.local/share/sandpit-2/x rw - fuse x rw
bad line
`
	got := mountsIn(info, "/home/u/.local/share/sandpit")
	if want := []string{"/home/u/.local/share/sandpit/volumes/a b"}; !slices.Equal(got, want) {
		t.Errorf("mountsIn = %q, want %q", got, want)
	}
	if got := unescapeMount(`a\134b\04`); got != `a\b\04` {
		t.Errorf("unescapeMount = %q", got)
	}
	if got := mountsBelow("/"); len(got) == 0 {
		t.Error("no mounts below /")
	}
	if got := mountsBelow(t.TempDir()); len(got) != 0 {
		t.Errorf("mounts below a new folder: %q", got)
	}
}

// A folder that the user cannot write to, as in a cache of Go modules, goes
// too.
func TestRemoveTreeReadOnly(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	putFile(t, filepath.Join(tree, "a", "b", "file"), "x")
	for _, d := range []string{"a/b", "a"} {
		if err := os.Chmod(filepath.Join(tree, d), 0o500); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeTree(t.Context(), paths.Paths{DataDir: dir, RuntimeDir: dir}, tree); err != nil {
		t.Fatal(err)
	}
	if exists(tree) {
		t.Error("the folder stays")
	}
}
