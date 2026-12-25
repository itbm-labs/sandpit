package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func link(t *testing.T, to, path string) {
	t.Helper()
	if err := os.Symlink(to, path); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("this user cannot make a symbolic link: ", err)
		}
		t.Fatal(err)
	}
}

// noTemp checks that dir has no temporary file.
func noTemp(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("a temporary file stayed: %s", e.Name())
		}
	}
}

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	for _, tc := range []struct {
		data string
		perm fs.FileMode
	}{{"one", 0o600}, {"", 0o644}, {"three", 0o600}} {
		if err := Write(p, []byte(tc.data), tc.perm); err != nil {
			t.Fatal(err)
		}
		if got := read(t, p); got != tc.data {
			t.Errorf("content %q, want %q", got, tc.data)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != tc.perm {
			t.Errorf("mode %o, want %o", fi.Mode().Perm(), tc.perm)
		}
	}
	noTemp(t, dir)
}

func TestWriteKeepsLinks(t *testing.T) {
	for _, tc := range []struct {
		name string
		// make makes the links and returns the path to write and the file
		// that must get the data.
		make func(t *testing.T, dir string) (path, want string)
	}{
		{"absolute", func(t *testing.T, dir string) (string, string) {
			want := filepath.Join(dir, "real", "f")
			link(t, want, filepath.Join(dir, "l"))
			return filepath.Join(dir, "l"), want
		}},
		{"relative", func(t *testing.T, dir string) (string, string) {
			link(t, filepath.Join("real", "f"), filepath.Join(dir, "l"))
			return filepath.Join(dir, "l"), filepath.Join(dir, "real", "f")
		}},
		{"chain", func(t *testing.T, dir string) (string, string) {
			link(t, filepath.Join("real", "f"), filepath.Join(dir, "l2"))
			link(t, "l2", filepath.Join(dir, "l1"))
			return filepath.Join(dir, "l1"), filepath.Join(dir, "real", "f")
		}},
		{"parent of a linked folder", func(t *testing.T, dir string) (string, string) {
			// dir/conf -> dir/real/conf, and conf/l -> ../f.
			if err := os.Mkdir(filepath.Join(dir, "real", "conf"), 0o700); err != nil {
				t.Fatal(err)
			}
			link(t, filepath.Join(dir, "real", "conf"), filepath.Join(dir, "conf"))
			link(t, filepath.Join("..", "f"), filepath.Join(dir, "real", "conf", "l"))
			return filepath.Join(dir, "conf", "l"), filepath.Join(dir, "real", "f")
		}},
	} {
		for _, exists := range []bool{true, false} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.Mkdir(filepath.Join(dir, "real"), 0o700); err != nil {
					t.Fatal(err)
				}
				path, want := tc.make(t, dir)
				if exists {
					if err := os.WriteFile(want, []byte("old"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := Write(path, []byte("new"), 0o600); err != nil {
					t.Fatal(err)
				}
				if got := read(t, want); got != "new" {
					t.Errorf("the target has %q", got)
				}
				if fi, err := os.Lstat(path); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
					t.Errorf("the link is gone: %v, %v", fi, err)
				}
				noTemp(t, dir)
				noTemp(t, filepath.Join(dir, "real"))
			})
		}
	}
}

func TestWriteErrors(t *testing.T) {
	dir := t.TempDir()
	link(t, "b", filepath.Join(dir, "a"))
	link(t, "a", filepath.Join(dir, "b"))
	link(t, filepath.Join("missing", "f"), filepath.Join(dir, "c"))
	if err := os.MkdirAll(filepath.Join(dir, "d", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"a",                            // a loop of links
		"c",                            // the folder of the target does not exist
		"d",                            // a folder
		filepath.Join("missing", "f2"), // the folder does not exist
	} {
		if err := Write(filepath.Join(dir, name), []byte("new"), 0o600); err == nil {
			t.Errorf("Write to %s: no error", name)
		}
	}
	for _, name := range []string{"a", "b", "c"} {
		if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			t.Errorf("the link %s is gone", name)
		}
	}
	noTemp(t, dir)
}

func TestWriteIf(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := Write(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	if err := WriteIf(p, []byte("new"), 0o600, func() error { return stop }); !errors.Is(err, stop) {
		t.Errorf("WriteIf = %v, want the error of the check", err)
	}
	if got := read(t, p); got != "old" {
		t.Errorf("content %q after a failed check", got)
	}
	if err := WriteIf(p, []byte("new"), 0o600, func() error {
		if got := read(t, p); got != "old" {
			t.Errorf("content %q in the check", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "new" {
		t.Errorf("content %q", got)
	}
	noTemp(t, dir)
}
