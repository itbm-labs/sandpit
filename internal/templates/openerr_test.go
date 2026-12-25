package templates

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Open gives a store that works when it cannot write the index, so that the
// daemon starts with a full disk. A folder with a file, in the place of the
// index, fails each write of it, also for root.
func TestOpenCannotWriteIndex(t *testing.T) {
	dir := t.TempDir()
	index := filepath.Join(dir, layoutName, "index.json")
	if err := os.MkdirAll(filepath.Join(index, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, &testUnpacker{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s.OpenErr() == nil {
		t.Fatal("OpenErr is nil after a failed write")
	}
	if l := s.List(); len(l) != 0 {
		t.Errorf("templates %v", l)
	}
	if err := os.RemoveAll(index); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(dir, &testUnpacker{}); err != nil || s.OpenErr() != nil {
		t.Fatalf("Open after the fix: %v, %v", err, s.OpenErr())
	}
	if !isDiskFile(index) {
		t.Error("the second Open did not write the index")
	}
}

// An open with no change writes no file, so it needs no free disk space.
func TestOpenWritesOnlyChanges(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(dir, &testUnpacker{}); err != nil {
		t.Fatal(err)
	}
	files := []string{indexName, filepath.Join(layoutName, "index.json"), filepath.Join(layoutName, "oci-layout")}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, f := range files {
		if err := os.Chtimes(filepath.Join(dir, f), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := Open(dir, &testUnpacker{}); err != nil || s.OpenErr() != nil {
		t.Fatalf("Open: %v, %v", err, s.OpenErr())
	}
	for _, f := range files {
		fi, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if !fi.ModTime().Equal(old) {
			t.Errorf("Open wrote %s with no change", f)
		}
	}
}
