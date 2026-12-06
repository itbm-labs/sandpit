//go:build unix

package unpack

import (
	"archive/tar"
	"bytes"
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func FuzzCleanName(f *testing.F) {
	for _, s := range []string{"a", "./a/", "/etc/passwd", "../x", "a/../b", "a\x00", "//", ".", "a/./b/.."} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		got, err := cleanName(name)
		if err != nil {
			return
		}
		if got == "" || strings.HasPrefix(got, "/") || strings.IndexByte(got, 0) >= 0 {
			t.Fatalf("cleanName(%q) = %q", name, got)
		}
		for _, elem := range strings.Split(got, "/") {
			if elem == ".." {
				t.Fatalf("cleanName(%q) = %q has ..", name, got)
			}
		}
		if path.Clean(got) != got {
			t.Fatalf("cleanName(%q) = %q is not clean", name, got)
		}
		if again, err := cleanName(got); err != nil || again != got {
			t.Fatalf("cleanName is not idempotent: %q -> %q -> %q, %v", name, got, again, err)
		}
	})
}

// FuzzTar extracts small archives with fuzzed names, types and link
// targets. "OUT" in a name or a link target is replaced with the path of a
// folder next to the target folder. Nothing may change outside the target
// folder.
func FuzzTar(f *testing.F) {
	f.Add("a", byte(tar.TypeSymlink), "OUT", "a/passwd", byte(tar.TypeReg), "", "x/.wh..wh..opq", byte(tar.TypeReg), "")
	f.Add("a", byte(tar.TypeSymlink), "/etc", "a/passwd", byte(tar.TypeReg), "", "b", byte(tar.TypeLink), "a/passwd")
	f.Add("../x", byte(tar.TypeReg), "", "OUT/x", byte(tar.TypeReg), "", "a", byte(tar.TypeLink), "../OUT/secret")
	f.Add("d/", byte(tar.TypeDir), "", "d/.wh.f", byte(tar.TypeReg), "", "d/f", byte(tar.TypeSymlink), "../../OUT")
	f.Add("l", byte(tar.TypeSymlink), "../OUT/secret", "l", byte(tar.TypeReg), "", "l2", byte(tar.TypeLink), "l")
	f.Add("a", byte(tar.TypeSymlink), ".", "a/a/a/b", byte(tar.TypeReg), "", "a/.wh.b", byte(tar.TypeReg), "")
	f.Fuzz(func(t *testing.T, n1 string, t1 byte, l1 string, n2 string, t2 byte, l2 string, n3 string, t3 byte, l3 string) {
		base := t.TempDir()
		outside := filepath.Join(base, "OUT")
		if err := os.Mkdir(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		secret := filepath.Join(outside, "secret")
		if err := os.WriteFile(secret, []byte("s"), 0o644); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(base, "dst")
		sub := func(s string) string { return strings.ReplaceAll(s, "OUT", outside) }

		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, e := range []struct {
			n string
			t byte
			l string
		}{{n1, t1, l1}, {n2, t2, l2}, {n3, t3, l3}} {
			typ := e.t
			switch typ % 6 {
			case 0:
				typ = tar.TypeReg
			case 1:
				typ = tar.TypeDir
			case 2:
				typ = tar.TypeSymlink
			case 3:
				typ = tar.TypeLink
			case 4:
				typ = tar.TypeFifo
			default:
				typ = tar.TypeReg
			}
			h := &tar.Header{Name: sub(e.n), Typeflag: typ, Mode: 0o755, Format: tar.FormatPAX}
			if typ == tar.TypeSymlink || typ == tar.TypeLink {
				h.Linkname = sub(e.l)
			}
			if typ == tar.TypeReg {
				h.Size = 1
			}
			if err := tw.WriteHeader(h); err != nil {
				return
			}
			if typ == tar.TypeReg {
				tw.Write([]byte("p"))
			}
		}
		if err := tw.Close(); err != nil {
			return
		}
		_ = Tar(context.Background(), &buf, dst, Options{})

		// Nothing outside dst may change.
		entries, err := os.ReadDir(base)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Name() != "OUT" && e.Name() != "dst" {
				t.Fatalf("entry %q made outside the target folder", e.Name())
			}
		}
		out, _ := os.ReadDir(outside)
		if len(out) != 1 {
			t.Fatalf("outside folder has %d entries", len(out))
		}
		if b, err := os.ReadFile(secret); err != nil || string(b) != "s" {
			t.Fatalf("outside file changed: %q, %v", b, err)
		}
		fi, err := os.Lstat(secret)
		if err != nil || fi.Mode() != 0o644 {
			t.Fatalf("outside file mode changed: %v", fi.Mode())
		}
		// Each hard link in dst must point to a file in dst: count the
		// links of the outside file.
		if fi.Sys() != nil {
			if n := nlink(fi); n != 1 {
				t.Fatalf("outside file has %d links", n)
			}
		}
	})
}

func nlink(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}
