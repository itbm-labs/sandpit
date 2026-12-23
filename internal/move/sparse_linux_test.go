package move

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// allocated returns the number of bytes that the file system allocated for
// the file p.
func allocated(t testing.TB, p string) int64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat data")
	}
	return st.Blocks * 512
}

// needHoles skips the test when the file system of dir does not keep
// holes.
func needHoles(t *testing.T, dir string) {
	t.Helper()
	p := filepath.Join(dir, "probe")
	f, err := CreateSparse(p, 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	defer os.Remove(p)
	if allocated(t, p) > 1<<20 {
		t.Skip("the file system of the test folder does not keep holes")
	}
}

func TestExtentsFindsHoles(t *testing.T) {
	dir := t.TempDir()
	needHoles(t, dir)
	const size = 64 << 20
	p := filepath.Join(dir, "disk.img")
	f, err := CreateSparse(p, size)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("start"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("middle"), 32<<20); err != nil {
		t.Fatal(err)
	}
	var got []Extent
	var total int64
	if err := Extents(f, func(e Extent) error {
		got = append(got, e)
		total += e.Size
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	checkExtents(t, data, got)
	if len(got) != 2 || total > 2<<20 {
		t.Fatalf("extents = %v (%d bytes); the holes were not found", got, total)
	}
}

func TestWriteSparseKeepsHoles(t *testing.T) {
	dir := t.TempDir()
	needHoles(t, dir)
	const size = 64 << 20
	p := filepath.Join(dir, "disk.img")
	f, err := CreateSparse(p, size)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data := pattern(size, 10, 40<<20, size-1)
	if err := WriteSparse(f, 0, bytes.NewReader(data), size); err != nil {
		t.Fatal(err)
	}
	if n := allocated(t, p); n > 1<<20 {
		t.Fatalf("the file has %d allocated bytes after WriteSparse", n)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("the file does not have the data")
	}
}
