package layoutstage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzStageLayout stages a tar stream as an OCI image layout. StageTar must
// not panic, must write only allowed regular files into the staging folder,
// and must keep only blobs whose digest is their name.
func FuzzStageLayout(f *testing.F) {
	l := newLayout(f)
	f.Add(tarOf(f, l))
	f.Add(tarOf(f, l.replace(LayoutFile, []byte(`{"imageLayoutVersion":"9"}`))))
	f.Add(tarOf(f, testLayout{files: l.files[:3]}))
	data := tarOf(f, l)
	f.Add(data[:len(data)/2])
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "stage")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		d, err := StageTar(context.Background(), dir, bytes.NewReader(data), Options{MaxFiles: 32, MaxBytes: 1 << 20})
		if err != nil {
			if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrLimit) {
				t.Fatalf("StageTar error does not match ErrInvalid or ErrLimit: %v", err)
			}
		} else if h, ok := strings.CutPrefix(d, "sha256:"); !ok || !isHex64(h) {
			t.Fatalf("digest %q", d)
		}
		if names, _ := os.ReadDir(parent); len(names) != 1 {
			t.Fatalf("StageTar wrote outside the staging folder: %v", names)
		}
		err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			rel = filepath.ToSlash(rel)
			if e.IsDir() {
				if rel != "." && rel != "blobs" && rel != "blobs/sha256" {
					t.Errorf("folder %q", rel)
				}
				return nil
			}
			if !e.Type().IsRegular() {
				t.Errorf("%q is not a regular file", rel)
			}
			if CheckName(rel) != nil {
				t.Errorf("file %q is not allowed", rel)
			}
			if h, ok := strings.CutPrefix(rel, BlobPrefix); ok {
				b, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				sum := sha256.Sum256(b)
				if hex.EncodeToString(sum[:]) != h {
					t.Errorf("blob %q has another digest", rel)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}
