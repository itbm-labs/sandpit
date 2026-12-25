package realpath

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// directOK are the files that can use filepath.EvalSymlinks: the code runs
// only on Linux or macOS, or the path is the path of a program and no
// check uses the result.
var directOK = map[string]bool{
	"internal/realpath/realpath_other.go":            true,
	"internal/realpath/realpath_windows.go":          true,
	"internal/backend/gvisor/runscpath/runscpath.go": true,
	"internal/cli/doctor.go":                         true,
	"internal/daemon/drivers_plugin_unix.go":         true,
	"internal/guest/agent/files.go":                  true,
	"internal/guest/agent/fsutil.go":                 true,
	"internal/nsexec/nsexec.go":                      true,
	"internal/vmm/vz/profile.go":                     true,
	"test/kittck/adapter/state.go":                   true,
	"desktop/internal/locate/locate.go":              true,
	"desktop/internal/update/install.go":             true,
}

// TestNoDirectEvalSymlinks checks that host code uses Eval.
func TestNoDirectEvalSymlinks(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if n := e.Name(); n == "node_modules" || n == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte("filepath.EvalSymlinks(")) || bytes.Contains(b, []byte("filepath.EvalSymlinks,")) || bytes.Contains(b, []byte("filepath.EvalSymlinks}")) {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			found[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f := range found {
		if !directOK[f] {
			t.Errorf("%s uses filepath.EvalSymlinks, which does not follow a junction on Windows: use realpath.Eval", f)
		}
	}
	for f := range directOK {
		if !found[f] {
			t.Errorf("%s does not use filepath.EvalSymlinks: remove it from directOK", f)
		}
	}
}

func TestEvalLink(t *testing.T) {
	base, err := Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(base, link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	if got, err := Eval(link); err != nil || got != base {
		t.Errorf("Eval = %q, %v, want %q", got, err, base)
	}
}

func TestMayLink(t *testing.T) {
	for _, tc := range []struct {
		goos string
		mode fs.FileMode
		want bool
	}{
		{"linux", fs.ModeSymlink | 0o777, true},
		{"linux", fs.ModeIrregular, false},
		{"windows", fs.ModeSymlink, true},
		{"windows", fs.ModeIrregular, true},
		{"windows", fs.ModeDir | 0o777, false},
		{"windows", 0o666, false},
	} {
		if got := mayLink(tc.goos, tc.mode); got != tc.want {
			t.Errorf("mayLink(%s, %v) = %v", tc.goos, tc.mode, got)
		}
	}
}

// TestSame checks two spellings of a path. A hard link stands for the second
// spelling on a disk that knows the letter case.
func TestSame(t *testing.T) {
	dir, err := Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	upper, lower := filepath.Join(dir, "App"), filepath.Join(dir, "app")
	if Same(upper, lower) {
		t.Error("two paths that do not exist are the same")
	}
	if err := os.WriteFile(upper, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lower); err != nil {
		if err := os.Link(upper, lower); err != nil {
			t.Skip(err)
		}
	}
	other := filepath.Join(dir, "other")
	if err := os.Link(upper, other); err != nil {
		t.Skip(err)
	}
	if !Same(upper, upper) || !Same(upper, lower) {
		t.Error("the spellings of one path are not the same")
	}
	if Same(upper, other) {
		t.Error("a link with another name is the same")
	}

	one, two := filepath.Join(dir, "Src"), filepath.Join(dir, "src")
	if err := os.Mkdir(one, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(two, 0o700); err != nil {
		return // The disk does not know the letter case.
	}
	if Same(one, two) {
		t.Error("two folders are the same")
	}
}
