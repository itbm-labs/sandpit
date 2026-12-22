//go:build linux

package overlay

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// tarEntry is one entry of a tar stream in a test.
type tarEntry struct {
	hdr  *tar.Header
	data string
}

func readTar(t *testing.T, b []byte) []tarEntry {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(b))
	var out []tarEntry
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tarEntry{hdr, string(data)})
	}
}

func TestReviewTar(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.dir("d", 0o750)
	tr.file("d/f", "hello", 0o4755)
	tr.file("e", "", 0o600)
	tr.link("l", "../x")
	tr.file("big", strings.Repeat("0123456789", 100000), 0o644)
	var buf bytes.Buffer
	paths := []string{"l", "d/f", "d", "e", "big", "d/f"}
	if err := ReviewTar(context.Background(), tr.root, paths, true, &buf); err != nil {
		t.Fatal(err)
	}
	got := readTar(t, buf.Bytes())
	if len(got) != len(paths) {
		t.Fatalf("%d entries, want %d", len(got), len(paths))
	}
	want := []struct {
		name string
		typ  byte
		mode int64
		data string
		link string
	}{
		{"l", tar.TypeSymlink, 0o777, "", "../x"},
		{"d/f", tar.TypeReg, 0o4755, "hello", ""},
		{"d/", tar.TypeDir, 0o750, "", ""},
		{"e", tar.TypeReg, 0o600, "", ""},
		{"big", tar.TypeReg, 0o644, tr.read("big"), ""},
		{"d/f", tar.TypeReg, 0o4755, "hello", ""},
	}
	for i, w := range want {
		h := got[i].hdr
		if h.Name != w.name || h.Typeflag != w.typ || h.Mode != w.mode || got[i].data != w.data || h.Linkname != w.link {
			t.Errorf("entry %d: %q type %c mode %o link %q size %d, want %+v", i, h.Name, h.Typeflag, h.Mode, h.Linkname, h.Size, w)
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" {
			t.Errorf("entry %d has an owner: %+v", i, h)
		}
	}
	// No paths: an empty tar stream.
	buf.Reset()
	if err := ReviewTar(context.Background(), tr.root, nil, false, &buf); err != nil || len(readTar(t, buf.Bytes())) != 0 {
		t.Fatalf("no paths: %v", err)
	}
}

// ReviewTar never follows a symbolic link in a parent, also not to a folder
// in the upper layer.
func TestReviewTarLinkInParent(t *testing.T) {
	base := t.TempDir()
	out := newTree(t, filepath.Join(base, "outside"))
	out.file("secret", "secret", 0o644)
	tr := newTree(t, filepath.Join(base, "upper"))
	tr.dir("d", 0o755)
	tr.file("d/f", "inside", 0o644)
	tr.link("in", "d")
	tr.link("out", out.root)
	tr.link("rel", "../outside")
	for _, p := range []string{"in/f", "out/secret", "rel/secret"} {
		var buf bytes.Buffer
		err := ReviewTar(context.Background(), tr.root, []string{p}, false, &buf)
		if err == nil || !strings.Contains(err.Error(), "is not a folder") {
			t.Errorf("%s: %v", p, err)
		}
		if strings.Contains(buf.String(), "secret") || strings.Contains(buf.String(), "inside") {
			t.Errorf("%s: the stream has the data of a file behind a link", p)
		}
	}
}

func TestReviewTarRefuses(t *testing.T) {
	for _, userXattr := range prefixes() {
		t.Run(modeName(userXattr), func(t *testing.T) {
			own := xattrPrefix(userXattr)
			tr := newTree(t, t.TempDir())
			tr.whiteout("w")
			tr.fifo("p")
			tr.file("xw", "", 0o644)
			tr.xattr("xw", own+"whiteout", "")
			tr.file("mc", "data", 0o644)
			tr.xattr("mc", own+"metacopy", "")
			tr.link("badlink", "t\xff")
			tr.file("f", "f", 0o644)
			for _, paths := range [][]string{
				{"w"}, {"p"}, {"xw"}, {"mc"}, {"badlink"}, {"missing"}, {"f/x"}, {"../f"}, {"/f"}, {"f/"}, {`f\x`},
				make([]string, 4097),
			} {
				if err := ReviewTar(context.Background(), tr.root, paths, userXattr, io.Discard); err == nil {
					t.Errorf("ReviewTar(%.40q) passed", paths)
				}
			}
			if err := ReviewTar(context.Background(), tr.root, []string{"f"}, userXattr, io.Discard); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := ReviewTar(ctx, tr.root, []string{"f"}, userXattr, io.Discard); !errors.Is(err, context.Canceled) {
				t.Errorf("ReviewTar with a cancelled context: %v", err)
			}
		})
	}
}
