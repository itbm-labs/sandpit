//go:build linux

package overlay

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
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

// readBatches reads review batches up to the last one. It returns the
// entries, and true when the list is truncated.
func readBatches(t *testing.T, r io.Reader) ([]guestproto.ReviewEntry, bool) {
	t.Helper()
	var out []guestproto.ReviewEntry
	for {
		b, err := guestproto.ReadReviewBatch(r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b.Entries...)
		if b.Done {
			return out, b.Truncated
		}
	}
}

func TestWriteReviewList(t *testing.T) {
	ctx := context.Background()
	tr := newTree(t, t.TempDir())
	var buf bytes.Buffer
	// An empty upper layer gives one last batch.
	if truncated, err := WriteReviewList(ctx, tr.root, ReviewOptions{}, &buf); err != nil || truncated {
		t.Fatal(truncated, err)
	}
	if list, truncated := readBatches(t, &buf); len(list) != 0 || truncated || buf.Len() != 0 {
		t.Errorf("the empty list: %+v, %v, %d bytes", list, truncated, buf.Len())
	}
	// More entries than one batch.
	n := guestproto.MaxReviewBatch + 3
	for i := range n {
		tr.file(fmt.Sprintf("f%05d", i), "x", 0o644)
	}
	for _, o := range []ReviewOptions{{}, {HashBudget: -1}, {MaxEntries: 5}} {
		buf.Reset()
		truncated, err := WriteReviewList(ctx, tr.root, o, &buf)
		if err != nil {
			t.Fatal(err)
		}
		list, got := readBatches(t, &buf)
		want := n
		if o.MaxEntries > 0 {
			want = o.MaxEntries
		}
		if len(list) != want || got != truncated || truncated != (o.MaxEntries > 0) {
			t.Fatalf("%+v: %d entries, truncated %v and %v", o, len(list), truncated, got)
		}
		for i, e := range list {
			if e.Path != fmt.Sprintf("f%05d", i) || e.Size != 1 || (e.SHA256 == "") != (o.HashBudget < 0) {
				t.Fatalf("%+v: entry %d is %+v", o, i, e)
			}
		}
	}
	// After an error, there is no last batch.
	stop := errors.New("stop")
	if _, err := WriteReviewList(ctx, tr.root, ReviewOptions{}, errWriter{stop}); !errors.Is(err, stop) {
		t.Errorf("a writer that fails: %v", err)
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func TestBootList(t *testing.T) {
	ctx := context.Background()
	tr := newTree(t, filepath.Join(t.TempDir(), "upper"))
	tr.file("a", "a", 0o644)
	dir := t.TempDir()
	const name = "boot.list"
	read := func() []guestproto.ReviewEntry {
		t.Helper()
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if fi, err := f.Stat(); err != nil || fi.Mode() != 0o600 {
			t.Errorf("the mode of the list: %v, %v", fi.Mode(), err)
		}
		list, _ := readBatches(t, f)
		return list
	}
	if err := RemoveBootList(dir, name); err != nil {
		t.Errorf("remove a list that does not exist: %v", err)
	}
	// A temporary file of a start that failed does not stop the next
	// start, and a link at its name is not followed.
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, name+".tmp")); err != nil {
		t.Fatal(err)
	}
	if err := WriteBootList(ctx, tr.root, dir, name, false); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Errorf("the target of the link: %q, %v", b, err)
	}
	if list := read(); len(list) != 1 || list[0].Path != "a" || list[0].SHA256 != "" {
		t.Errorf("the list: %+v", list)
	}
	tr.file("b", "b", 0o644)
	if err := WriteBootList(ctx, tr.root, dir, name, false); err != nil {
		t.Fatal(err)
	}
	if list := read(); len(list) != 2 {
		t.Errorf("the second list: %+v", list)
	}
	// A list that fails leaves no file.
	if err := RemoveBootList(dir, name); err != nil {
		t.Fatal(err)
	}
	if err := WriteBootList(ctx, filepath.Join(tr.root, "missing"), dir, name, false); err == nil {
		t.Error("the list of a missing folder worked")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("files after a failure: %v, %v", entries, err)
	}
}
