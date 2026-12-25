package hosttest

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// recorder records if a check failed.
type recorder struct {
	testing.TB
	failed bool
}

func (r *recorder) Helper()               {}
func (r *recorder) Error(...any)          { r.failed = true }
func (r *recorder) Errorf(string, ...any) { r.failed = true }

func TestPath(t *testing.T) {
	if p := Path("/opt/x/y"); !filepath.IsAbs(p) || filepath.Clean(p) != p || filepath.Base(p) != "y" {
		t.Errorf("Path gives %q, which is not an absolute, clean path", p)
	}
}

func TestCheckMode(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	CheckMode(t, file, 0o600)
	CheckMode(t, dir, 0o700)
	for _, tc := range []struct {
		path string
		want fs.FileMode
	}{{file, 0o400}, {filepath.Join(dir, "none"), 0o600}} {
		r := &recorder{TB: t}
		if CheckMode(r, tc.path, tc.want); !r.failed {
			t.Errorf("CheckMode(%s, %v) does not fail", tc.path, tc.want)
		}
	}
	for _, tc := range []struct {
		dir        bool
		mode, want fs.FileMode
	}{{false, 0o600, 0o666}, {false, 0o444, 0o444}, {true, 0o700, 0o777}} {
		if got := hostMode("windows", tc.dir, tc.mode); got != tc.want {
			t.Errorf("hostMode(windows, %v, %v) = %v, want %v", tc.dir, tc.mode, got, tc.want)
		}
	}
}
