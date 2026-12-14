package unpack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func tarOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTar(t *testing.T) {
	dst := t.TempDir()
	if err := Tar(context.Background(), bytes.NewReader(tarOf(t, map[string]string{"etc/hostname": "box\n"})), dst, Options{SkipDevices: true}); err != nil {
		t.Fatalf("Tar: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "etc", "hostname")); err != nil || string(b) != "box\n" {
		t.Errorf("etc/hostname = %q, %v", b, err)
	}
	// A path that leaves the target folder is refused.
	err := Tar(context.Background(), bytes.NewReader(tarOf(t, map[string]string{"../escape": "x"})), dst, Options{SkipDevices: true})
	if err == nil {
		t.Error("Tar takes a path with ..")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dst), "escape")); err == nil {
		t.Error("Tar wrote outside the target folder")
	}
	// The size limit applies.
	err = Tar(context.Background(), bytes.NewReader(tarOf(t, map[string]string{"big": "0123456789"})), t.TempDir(), Options{SkipDevices: true, MaxBytes: 5})
	if err == nil {
		t.Error("Tar ignores MaxBytes")
	}
}

func TestLayers(t *testing.T) {
	dir := t.TempDir()
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(tarOf(t, map[string]string{"a.txt": "one"})); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	l1 := filepath.Join(dir, "l1")
	l2 := filepath.Join(dir, "l2")
	if err := os.WriteFile(l1, gz.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l2, tarOf(t, map[string]string{"a.txt": "two", ".wh.gone": ""}), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "rootfs")
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Layers(context.Background(), []string{l1, l2}, dst, Options{SkipDevices: true}); err != nil {
		t.Fatalf("Layers: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "a.txt")); err != nil || string(b) != "two" {
		t.Errorf("a.txt = %q, %v; the later layer must win", b, err)
	}
	if DefaultMaxBytes <= 0 {
		t.Error("DefaultMaxBytes is not positive")
	}
}
