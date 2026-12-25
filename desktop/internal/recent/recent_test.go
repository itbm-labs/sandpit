package recent

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestStore(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "state", "desktop-folders.json")
	s := NewStore(file)
	if l, err := s.List(); err != nil || len(l) != 0 {
		t.Fatalf("with no file: %q, %v", l, err)
	}
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, p := range []string{a, b, a} {
		if err := s.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	// Another process reads the same list.
	if l, err := NewStore(file).List(); err != nil || !slices.Equal(l, []string{a, b}) {
		t.Errorf("the list is %q, %v", l, err)
	}
	if fi, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("the file has the mode %v, %v", fi.Mode(), err)
	}
	for i := range Max + 3 {
		if err := s.Add(filepath.Join(dir, fmt.Sprint("p", i))); err != nil {
			t.Fatal(err)
		}
	}
	l, err := s.List()
	if err != nil || len(l) != Max || l[0] != filepath.Join(dir, fmt.Sprint("p", Max+2)) {
		t.Errorf("the full list is %q, %v", l, err)
	}
	if e, err := os.ReadDir(filepath.Dir(file)); err != nil || len(e) != 1 {
		t.Errorf("the folder has %v, %v", e, err)
	}
}

func TestStoreBadValues(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(filepath.Join(dir, "desktop-folders.json"))
	for _, p := range []string{"", "a/b", dir + "/../x", dir + "/a\nb", dir + "/a\u202eb", dir + "/\xff", dir + "/" + strings.Repeat("x", MaxPath)} {
		if err := s.Add(p); err == nil {
			t.Errorf("Add(%q) did not fail", p)
		}
	}
	// A broken file is an error, and the next folder replaces it.
	if err := os.WriteFile(s.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := s.List(); err == nil {
		t.Errorf("a broken file gives %q", l)
	}
	if err := s.Add(dir); err != nil {
		t.Fatal(err)
	}
	if l, err := s.List(); err != nil || !slices.Equal(l, []string{dir}) {
		t.Errorf("the list is %q, %v", l, err)
	}
	// A folder in place of the file.
	if _, err := NewStore(dir).List(); err == nil {
		t.Error("a folder in place of the file did not fail")
	}
}

// A file that another program changed gives only valid paths.
func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"folders":["/a","/a","b","/c/../d","/x\u202e"]}`))
	f.Add([]byte(`{"folders":null}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		l, err := parse(data)
		if err != nil {
			return
		}
		if len(l) > Max {
			t.Fatalf("%d folders", len(l))
		}
		for i, p := range l {
			if !valid(p) || slices.Contains(l[:i], p) {
				t.Fatalf("bad entry %q in %q", p, l)
			}
		}
	})
}
