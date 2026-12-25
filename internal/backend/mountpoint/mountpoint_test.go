package mountpoint

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
)

func TestMake(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(base, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, p), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".env", "SECRET")
	write("dir/x", "x")
	for link, target := range map[string]string{"out": outside, "in": "dir", "link.env": ".env"} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
	}
	for _, c := range []struct {
		rel  string
		file bool
		err  string
	}{
		{"node_modules", false, ""},
		{"a/b/c", false, ""},
		{"dir", false, ""},
		{".env", true, ""},
		{"a/new.env", true, ""},
		{"n/e/w/.env", true, ""},
		{".env", false, "is not a folder"},
		{".env/x", true, "is not a folder"},
		{"dir", true, "is a folder, not a file"},
		{"link.env", true, "is a symbolic link, not a file"},
		{"in", false, "is not a folder"},
		{"in/y", true, "is not a folder"},
		{"out/y", true, "is not a folder"},
		{"out/y", false, "is not a folder"},
	} {
		// The second call finds the entries of the first one.
		for range 2 {
			err := Make(base, c.rel, c.file)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Errorf("Make(%q, %v) = %v, want an error with %q", c.rel, c.file, err, c.err)
				}
				continue
			}
			if err != nil {
				t.Errorf("Make(%q, %v) = %v", c.rel, c.file, err)
				continue
			}
			fi, err := os.Lstat(filepath.Join(base, c.rel))
			if err != nil || fi.IsDir() == c.file || c.file && !fi.Mode().IsRegular() {
				t.Errorf("Make(%q, %v): %v, %v", c.rel, c.file, fi, err)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(base, ".env")); err != nil || string(b) != "SECRET" {
		t.Errorf("Make changed a file: %q, %v", b, err)
	}
	var names []string
	_ = filepath.WalkDir(outside, func(p string, _ fs.DirEntry, _ error) error { names = append(names, p); return nil })
	if len(names) != 1 {
		t.Errorf("Make wrote out of the folder: %q", names)
	}
}

func TestFind(t *testing.T) {
	mounts := []backend.Mount{{Destination: "/w"}, {Destination: "/w/data"}, {Destination: "/other"}}
	for p, want := range map[string]int{"/w/.env": 0, "/w/data/x": 1, "/w/data": 0, "/w/database": 0, "/w": -1, "/www/x": -1, "/x": -1, "/other/a/b": 2} {
		if got := Find(mounts, p); got != want {
			t.Errorf("Find(%q) = %d, want %d", p, got, want)
		}
	}
}
