//go:build linux

package agent

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

type tarEntry struct {
	name     string
	typ      byte
	body     string
	linkname string
	mode     int64
}

func makeTar(t testing.TB, entries []tarEntry) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.linkname, Mode: mode, Size: int64(len(e.body)),
			ModTime: time.Unix(1700000000, 0), Format: tar.FormatPAX}
		if e.typ != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Size > 0 {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// sandbox is a parent folder with a target folder and a sentinel file. The
// tests check that the extraction never changes the parent.
func newExtractTarget(t testing.TB) (parent, target string) {
	parent = t.TempDir()
	target = filepath.Join(parent, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "sentinel"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, "outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	return parent, target
}

func checkParentUnchanged(t testing.TB, parent string) {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "outside,sentinel,target" {
		t.Fatalf("the parent folder changed: %v", names)
	}
	if b, err := os.ReadFile(filepath.Join(parent, "sentinel")); err != nil || string(b) != "keep" {
		t.Fatalf("the sentinel changed: %q %v", b, err)
	}
	if out, _ := os.ReadDir(filepath.Join(parent, "outside")); len(out) != 0 {
		t.Fatalf("a file was written outside: %v", out)
	}
}

func extractInto(t testing.TB, target string, data []byte) error {
	return extractLimit(t, target, data, maxPutBytes)
}

func extractLimit(t testing.TB, target string, data []byte, max int64) error {
	root, err := os.OpenRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	x := newExtractor(root, -1, -1)
	x.max = max
	return x.extract(bytes.NewReader(data))
}

func TestExtract(t *testing.T) {
	parent, target := newExtractTarget(t)
	data := makeTar(t, []tarEntry{
		{name: "./", typ: tar.TypeDir, mode: 0o700},
		{name: "dir/", typ: tar.TypeDir, mode: 0o750},
		{name: "dir/file.txt", typ: tar.TypeReg, body: "hello", mode: 0o640},
		{name: "dir/run.sh", typ: tar.TypeReg, body: "#!/bin/sh\n", mode: 0o4755},
		{name: "dir/link", typ: tar.TypeSymlink, linkname: "file.txt"},
		{name: "dir/up", typ: tar.TypeSymlink, linkname: "../top"},
		{name: "dir/hard", typ: tar.TypeLink, linkname: "dir/file.txt"},
		{name: "deep/a/b/c.txt", typ: tar.TypeReg, body: "c"},
		{name: "fifo", typ: tar.TypeFifo},
		{name: "top", typ: tar.TypeReg, body: "1"},
		{name: "top", typ: tar.TypeReg, body: "2"},
	})
	if err := extractInto(t, target, data); err != nil {
		t.Fatal(err)
	}
	checkParentUnchanged(t, parent)
	if b := readTestFile(t, filepath.Join(target, "dir/file.txt")); b != "hello" {
		t.Fatalf("got %q", b)
	}
	if b := readTestFile(t, filepath.Join(target, "dir/hard")); b != "hello" {
		t.Fatalf("hard link %q", b)
	}
	if b := readTestFile(t, filepath.Join(target, "top")); b != "2" {
		t.Fatalf("top %q", b)
	}
	if l, err := os.Readlink(filepath.Join(target, "dir/link")); err != nil || l != "file.txt" {
		t.Fatalf("link %q %v", l, err)
	}
	fi, err := os.Stat(filepath.Join(target, "dir"))
	if err != nil || fi.Mode().Perm() != 0o750 || !fi.ModTime().Equal(time.Unix(1700000000, 0)) {
		t.Fatalf("dir %v %v", fi.Mode(), err)
	}
	fi, _ = os.Stat(filepath.Join(target, "dir/file.txt"))
	if fi.Mode().Perm() != 0o640 || !fi.ModTime().Equal(time.Unix(1700000000, 0)) {
		t.Fatalf("file mode %v time %v", fi.Mode(), fi.ModTime())
	}
	fi, _ = os.Stat(filepath.Join(target, "dir/run.sh"))
	if fi.Mode() != 0o755 {
		t.Fatalf("set-user-ID bit kept: %v", fi.Mode())
	}
	// The target folder itself keeps its mode.
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o755 {
		t.Fatalf("target mode %v", fi.Mode())
	}
	if _, err := os.Lstat(filepath.Join(target, "fifo")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a FIFO was made")
	}
}

func TestExtractRefusesEscapes(t *testing.T) {
	tests := []struct {
		name    string
		entries []tarEntry
		setup   func(target, parent string)
	}{
		{name: "dot dot", entries: []tarEntry{{name: "../outside/x", typ: tar.TypeReg, body: "x"}}},
		{name: "dot dot inside", entries: []tarEntry{{name: "a/../../outside/x", typ: tar.TypeReg, body: "x"}}},
		{name: "absolute", entries: []tarEntry{{name: "/outside/x", typ: tar.TypeReg, body: "x"}}},
		{name: "file through own symlink", entries: []tarEntry{
			{name: "sub/", typ: tar.TypeDir},
			{name: "l", typ: tar.TypeSymlink, linkname: "sub"},
			{name: "l/x", typ: tar.TypeReg, body: "x"},
		}},
		{name: "file through own symlink up", entries: []tarEntry{
			{name: "l", typ: tar.TypeSymlink, linkname: "../outside"},
			{name: "l/x", typ: tar.TypeReg, body: "x"},
		}},
		{name: "folder through own absolute symlink", entries: []tarEntry{
			{name: "a/l", typ: tar.TypeSymlink, linkname: "/"},
			{name: "a/l/tmp/x/", typ: tar.TypeDir},
		}},
		{name: "symlink through own symlink", entries: []tarEntry{
			{name: "l", typ: tar.TypeSymlink, linkname: "../outside"},
			{name: "l/s", typ: tar.TypeSymlink, linkname: "x"},
		}},
		{name: "hard link through own symlink", entries: []tarEntry{
			{name: "f", typ: tar.TypeReg, body: "x"},
			{name: "l", typ: tar.TypeSymlink, linkname: "../outside"},
			{name: "l/h", typ: tar.TypeLink, linkname: "f"},
		}},
		{name: "folder entry replaced by a symlink", entries: []tarEntry{
			{name: "d/", typ: tar.TypeDir},
			{name: "d", typ: tar.TypeSymlink, linkname: "../outside"},
			{name: "d/x", typ: tar.TypeReg, body: "x"},
		}},
		{name: "symlink with an empty target", entries: []tarEntry{{name: "l", typ: tar.TypeSymlink, linkname: ""}}},
		{name: "file through existing symlink", entries: []tarEntry{{name: "evil/x", typ: tar.TypeReg, body: "x"}},
			setup: func(target, parent string) {
				_ = os.Symlink(filepath.Join(parent, "outside"), filepath.Join(target, "evil"))
			}},
		{name: "hard link out", entries: []tarEntry{{name: "h", typ: tar.TypeLink, linkname: "../sentinel"}}},
		{name: "hard link through symlink", entries: []tarEntry{{name: "h", typ: tar.TypeLink, linkname: "evil/x"}},
			setup: func(target, parent string) {
				_ = os.WriteFile(filepath.Join(parent, "outside", "x"), []byte("o"), 0o644)
				_ = os.Symlink(filepath.Join(parent, "outside"), filepath.Join(target, "evil"))
			}},
		{name: "replace the target with a file", entries: []tarEntry{{name: ".", typ: tar.TypeReg, body: "x"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parent, target := newExtractTarget(t)
			if tt.setup != nil {
				tt.setup(target, parent)
			}
			err := extractInto(t, target, makeTar(t, tt.entries))
			if err == nil {
				t.Fatal("no error")
			}
			if tt.name == "hard link through symlink" {
				_ = os.Remove(filepath.Join(parent, "outside", "x"))
			}
			checkParentUnchanged(t, parent)
		})
	}
}

func TestExtractReplacesExistingSymlink(t *testing.T) {
	parent, target := newExtractTarget(t)
	victim := filepath.Join(parent, "sentinel")
	if err := os.Symlink(victim, filepath.Join(target, "f")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(parent, "outside"), filepath.Join(target, "d")); err != nil {
		t.Fatal(err)
	}
	data := makeTar(t, []tarEntry{
		{name: "f", typ: tar.TypeReg, body: "new"},
		{name: "d/", typ: tar.TypeDir},
	})
	if err := extractInto(t, target, data); err != nil {
		t.Fatal(err)
	}
	checkParentUnchanged(t, parent)
	if fi, err := os.Lstat(filepath.Join(target, "f")); err != nil || !fi.Mode().IsRegular() {
		t.Fatal("the link was not replaced by a file")
	}
	if fi, err := os.Lstat(filepath.Join(target, "d")); err != nil || !fi.IsDir() {
		t.Fatal("the link was not replaced by a folder")
	}
}

func TestExtractSizeLimit(t *testing.T) {
	_, target := newExtractTarget(t)
	root, err := os.OpenRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	x := newExtractor(root, -1, -1)
	x.max = 10
	err = x.extract(bytes.NewReader(makeTar(t, []tarEntry{
		{name: "a", typ: tar.TypeReg, body: "123456"},
		{name: "b", typ: tar.TypeReg, body: "123456"},
	})))
	if err == nil || !strings.Contains(err.Error(), "GiB") {
		t.Fatalf("got %v", err)
	}
}

// A copy into a sandbox keeps each symbolic link as it is, also a link
// that points out of the target folder, as tar and docker cp do: a Python
// venv has bin/python -> /usr/bin/python3. The extractor never follows the
// links.
func TestExtractKeepsLinkTargets(t *testing.T) {
	parent, target := newExtractTarget(t)
	links := map[string]string{
		"venv/bin/python":       "/usr/bin/python3",
		"l":                     "../outside",
		"a/l":                   "../../outside",
		"a/b/s":                 "../c",
		"up":                    "a/b/s/../../..",
		"root":                  "/",
		"node_modules/.bin/tsc": "../typescript/bin/tsc",
	}
	var entries []tarEntry
	for name, link := range links {
		entries = append(entries, tarEntry{name: name, typ: tar.TypeSymlink, linkname: link})
	}
	entries = append(entries, tarEntry{name: "venv/pyvenv.cfg", typ: tar.TypeReg, body: "home = /usr/bin\n"})
	if err := extractInto(t, target, makeTar(t, entries)); err != nil {
		t.Fatal(err)
	}
	checkParentUnchanged(t, parent)
	for name, link := range links {
		if got, err := os.Readlink(filepath.Join(target, name)); err != nil || got != link {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, link)
		}
	}
	if got := readTestFile(t, filepath.Join(target, "venv/pyvenv.cfg")); got != "home = /usr/bin\n" {
		t.Errorf("pyvenv.cfg: %q", got)
	}
}

func TestCheckLinkTarget(t *testing.T) {
	for _, ok := range []string{"b", "../../x", "/etc/passwd", "/", "./x/./y"} {
		if err := checkLinkTarget(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a\x00b", strings.Repeat("a", maxNameLen+1)} {
		if err := checkLinkTarget(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestCleanEntryName(t *testing.T) {
	good := map[string]string{"a": "a", "./a/b/": "a/b", "a//b": "a/b", "./": ".", ".": "."}
	for in, want := range good {
		if got, err := cleanEntryName(in); err != nil || got != want {
			t.Errorf("%q: got %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "/a", "../a", "a/../../b", "a/..", "a\x00b", strings.Repeat("a", 5000)} {
		if _, err := cleanEntryName(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func readTar(t *testing.T, data []byte) map[string]*tar.Header {
	t.Helper()
	m := map[string]*tar.Header{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return m
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		h := *hdr
		h.PAXRecords = map[string]string{"body": string(body)}
		m[hdr.Name] = &h
	}
}

func TestTarWriter(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	writeTestFile(t, filepath.Join(src, "a.txt"), "aaa", 0o640)
	writeTestFile(t, filepath.Join(src, "sub", "b.txt"), "bb", 0o600)
	if err := os.Link(filepath.Join(src, "a.txt"), filepath.Join(src, "hard")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	mtime := time.Unix(1600000000, 0)
	_ = os.Chtimes(filepath.Join(src, "sub", "b.txt"), mtime, mtime)

	var buf bytes.Buffer
	w := &tarWriter{tw: tar.NewWriter(&buf), links: map[devIno]string{}}
	fi, _ := os.Lstat(src)
	if err := w.addTree(src, "src", fi); err != nil {
		t.Fatal(err)
	}
	if err := w.tw.Close(); err != nil {
		t.Fatal(err)
	}
	m := readTar(t, buf.Bytes())
	if h := m["src/"]; h == nil || h.Typeflag != tar.TypeDir {
		t.Fatalf("no top folder: %v", m)
	}
	if h := m["src/a.txt"]; h == nil || h.PAXRecords["body"] != "aaa" || h.Mode&0o777 != 0o640 || h.Uid != os.Getuid() {
		t.Fatalf("bad a.txt %+v", h)
	}
	if h := m["src/hard"]; h == nil || h.Typeflag != tar.TypeLink || h.Linkname != "src/a.txt" {
		t.Fatalf("bad hard link %+v", h)
	}
	if h := m["src/link"]; h == nil || h.Typeflag != tar.TypeSymlink || h.Linkname != "/etc/passwd" {
		t.Fatalf("bad symlink %+v", h)
	}
	if h := m["src/sub/b.txt"]; h == nil || !h.ModTime.Equal(mtime) {
		t.Fatalf("bad b.txt %+v", h)
	}
	if len(m) != 6 {
		t.Fatalf("got %d entries", len(m))
	}

	// The extractor keeps the absolute link of this stream as it is.
	parent, target := newExtractTarget(t)
	if err := extractInto(t, target, buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	checkParentUnchanged(t, parent)
	if l, err := os.Readlink(filepath.Join(target, "src/link")); err != nil || l != "/etc/passwd" {
		t.Fatalf("link %q %v", l, err)
	}
}

func TestCopyFileShrinks(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	writeTestFile(t, p, "0123456789", 0o644)
	fi, _ := os.Lstat(p)
	var buf bytes.Buffer
	w := &tarWriter{tw: tar.NewWriter(&buf), links: map[devIno]string{}}
	hdr, _ := tar.FileInfoHeader(fi, "")
	hdr.Name = "f"
	if err := w.tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	// The file shrinks after the header: the stream stays valid.
	if err := os.WriteFile(p, []byte("01"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := w.copyFile(p, fi, hdr.Size); err != nil {
		t.Fatal(err)
	}
	if err := w.tw.Close(); err != nil {
		t.Fatal(err)
	}
	m := readTar(t, buf.Bytes())
	if b := m["f"].PAXRecords["body"]; b != "01\x00\x00\x00\x00\x00\x00\x00\x00" {
		t.Fatalf("got %q", b)
	}
}

func FuzzExtract(f *testing.F) {
	f.Add(makeTar(f, []tarEntry{{name: "a/b", typ: tar.TypeReg, body: "x"}}))
	f.Add(makeTar(f, []tarEntry{{name: "l", typ: tar.TypeSymlink, linkname: "../x"}, {name: "l/y", typ: tar.TypeReg}}))
	f.Add(makeTar(f, []tarEntry{{name: "h", typ: tar.TypeLink, linkname: "../sentinel"}}))
	f.Fuzz(func(t *testing.T, data []byte) {
		parent, target := newExtractTarget(t)
		// A sparse entry can expand a short stream to a large file. A small
		// limit keeps the fuzz fast.
		_ = extractLimit(t, target, data, 4<<10)
		checkParentUnchanged(t, parent)
	})
}

// FuzzExtractEntries builds a tar stream from fuzzed entry fields: a link or
// folder entry, then a file entry that may go through it.
func FuzzExtractEntries(f *testing.F) {
	f.Add("l", "../outside", byte(tar.TypeSymlink), "l/x")
	f.Add("a/b", "../../outside", byte(tar.TypeSymlink), "a/b/c")
	f.Add("h", "../sentinel", byte(tar.TypeLink), "h")
	f.Add("d/", "", byte(tar.TypeDir), "d/../../x")
	f.Add("l", "/", byte(tar.TypeSymlink), "l/sentinel")
	f.Fuzz(func(t *testing.T, name1, link1 string, typ byte, name2 string) {
		switch typ {
		case tar.TypeSymlink, tar.TypeLink, tar.TypeDir, tar.TypeReg:
		default:
			typ = tar.TypeSymlink
		}
		parent, target := newExtractTarget(t)
		// Two names that point out of the target, when a symlink is followed.
		_ = os.Symlink(filepath.Join(parent, "outside"), filepath.Join(target, "pre"))
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		hdr := &tar.Header{Name: name1, Linkname: link1, Typeflag: typ, Mode: 0o755, Format: tar.FormatPAX}
		if tw.WriteHeader(hdr) != nil {
			return
		}
		if tw.WriteHeader(&tar.Header{Name: name2, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1, Format: tar.FormatPAX}) != nil {
			return
		}
		_, _ = tw.Write([]byte("x"))
		_ = tw.Close()
		_ = extractInto(t, target, buf.Bytes())
		checkParentUnchanged(t, parent)
	})
}
