//go:build linux || darwin

package unpack

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLutimesAt checks that lutimesAt changes the times of the symbolic
// link itself, relative to the folder, and that a zero time keeps the time.
func TestLutimesAt(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	want := time.Unix(1_000_000_000, 0)
	for _, mtime := range []time.Time{want, {}} {
		if err := lutimesAt(d, "link", want, mtime); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Lstat(link); err != nil || !fi.ModTime().Equal(want) {
			t.Errorf("mtime %v: the link has %v, %v", mtime, fi.ModTime(), err)
		}
	}
	if fi, err := os.Stat(target); err != nil || !fi.ModTime().Equal(before.ModTime()) {
		t.Errorf("the target of the link changed: %v, %v", fi.ModTime(), err)
	}
	if err := lutimesAt(d, "none", want, want); err == nil {
		t.Error("a missing link: no error")
	}
}
