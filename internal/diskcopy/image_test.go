package diskcopy

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyImage(t *testing.T) {
	for _, noClone := range []bool{false, true} {
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
		f, err := os.Create(src)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		size := int64(9*imageBlock + 12345)
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
		at := func(data string, off int64) {
			t.Helper()
			if _, err := f.WriteAt([]byte(data), off); err != nil {
				t.Fatal(err)
			}
		}
		at("first", 0)
		at("same", 3*imageBlock+5)
		at("changes", 5*imageBlock-3) // two blocks
		at("end", size-3)
		resumed := false
		res, err := CopyImage(t.Context(), src, dst, Options{NoClone: noClone, Pause: func(context.Context) (func(), error) {
			at("FIRST", 0)
			at("CHANGES", 5*imageBlock-3)
			at("new", 7*imageBlock)
			at("END", size-3)
			return func() { resumed = true }, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		if !resumed || res.Bytes == 0 || res.Files != 1 {
			t.Errorf("resumed %v, result %+v", resumed, res)
		}
		want, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("clone off %v: the copy is not the same", noClone)
		}
	}
}

// TestCopyImageClear removes data from the source in the pause, as a trim
// of the guest does.
func TestCopyImageClear(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.WriteFile(src, bytes.Repeat([]byte("x"), 3*imageBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := CopyImage(t.Context(), src, dst, Options{NoClone: true, Pause: func(context.Context) (func(), error) {
		if err := os.Truncate(src, 0); err != nil {
			return nil, err
		}
		return func() {}, os.Truncate(src, 3*imageBlock)
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, make([]byte, 3*imageBlock)) {
		t.Error("the copy still has the data that the guest removed")
	}
}

func TestCopyImageErrors(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.WriteFile(src, bytes.Repeat([]byte("x"), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := errors.New("no answer")
	dst := filepath.Join(dir, "dst")
	if _, err := CopyImage(t.Context(), src, dst, Options{Pause: func(context.Context) (func(), error) { return nil, bad }}); !errors.Is(err, bad) {
		t.Errorf("error %v, want %v", err, bad)
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Errorf("a copy that failed leaves its file: %v", err)
	}
	if err := os.WriteFile(dst, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CopyImage(t.Context(), src, dst, Options{}); err == nil {
		t.Error("a copy over a file that exists gives no error")
	}
	if data, _ := os.ReadFile(dst); string(data) != "keep" {
		t.Errorf("the file that existed has %q", data)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(src, link); err != nil {
		t.Skip(err)
	}
	if _, err := CopyImage(t.Context(), link, filepath.Join(dir, "new"), Options{}); err == nil {
		t.Error("a link as the source gives no error")
	}
}
