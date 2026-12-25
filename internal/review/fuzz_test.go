package review

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// unquotePath reads the C-style quoting of QuotePath back, as Git does.
func unquotePath(q string) (string, error) {
	if len(q) < 2 || q[0] != '"' || q[len(q)-1] != '"' {
		return q, nil
	}
	s := q[1 : len(q)-1]
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			return "", errors.New("a raw double quote in a quoted name")
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(s) {
			return "", errors.New("a backslash at the end")
		}
		switch s[i] {
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'v':
			b.WriteByte('\v')
		case 'f':
			b.WriteByte('\f')
		case 'r':
			b.WriteByte('\r')
		case '"', '\\':
			b.WriteByte(s[i])
		default:
			if i+3 > len(s) {
				return "", errors.New("a short octal escape")
			}
			n, err := strconv.ParseUint(s[i:i+3], 8, 8)
			if err != nil {
				return "", err
			}
			b.WriteByte(byte(n))
			i += 2
		}
	}
	return b.String(), nil
}

func FuzzQuotePath(f *testing.F) {
	for _, s := range []string{"", "a/b", "sp ace", "tab\t", "new\nline", `q"uote`, `back\slash`, "ü", "\x1b[31m", "\u202e", "\x7f", "\xff\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		q := QuotePath(s)
		if needsQuote(s) {
			if len(q) < 2 || q[0] != '"' || q[len(q)-1] != '"' {
				t.Fatalf("QuotePath(%q) = %q has no quotes", s, q)
			}
			for i := 0; i < len(q); i++ {
				if q[i] < 0x20 || q[i] >= 0x7f {
					t.Fatalf("QuotePath(%q) = %q has the byte %#x", s, q, q[i])
				}
			}
		} else if q != s {
			t.Fatalf("QuotePath(%q) = %q, want no change", s, q)
		}
		back, err := unquotePath(q)
		if err != nil {
			t.Fatalf("unquote %q: %v", q, err)
		}
		if back != s {
			t.Fatalf("unquote(QuotePath(%q)) = %q", s, back)
		}
	})
}

// applyHunks applies the hunks of unified to old. It checks the line
// numbers of each hunk header.
func applyHunks(old []byte, hunks []byte) ([]byte, int, int, error) {
	oldLines := strings.SplitAfter(string(old), "\n")
	if oldLines[len(oldLines)-1] == "" {
		oldLines = oldLines[:len(oldLines)-1]
	}
	text := strings.SplitAfter(string(hunks), "\n")
	if text[len(text)-1] == "" {
		text = text[:len(text)-1]
	}
	var out []string
	pos, added, deleted := 0, 0, 0
	for i := 0; i < len(text); {
		var a, b, c, d int
		if _, err := fmt.Sscanf(text[i], "@@ -%d,%d +%d,%d @@\n", &a, &b, &c, &d); err != nil {
			return nil, 0, 0, fmt.Errorf("line %d: not a hunk header: %q", i, text[i])
		}
		i++
		start := a - 1
		if b == 0 {
			start = a
		}
		if start < pos || start > len(oldLines) {
			return nil, 0, 0, fmt.Errorf("hunk at %d: bad old start %d", i, a)
		}
		out = append(out, oldLines[pos:start]...)
		pos = start
		newStart := c - 1
		if d == 0 {
			newStart = c
		}
		if len(out) != newStart {
			return nil, 0, 0, fmt.Errorf("hunk at %d: new start %d, but the output has %d lines", i, c, len(out))
		}
		nOld, nNew := 0, 0
		for i < len(text) && !strings.HasPrefix(text[i], "@@ ") {
			line := text[i]
			i++
			content := line[1:]
			if i < len(text) && text[i] == "\\ No newline at end of file\n" {
				content = strings.TrimSuffix(content, "\n")
				i++
			}
			switch line[0] {
			case ' ', '-':
				if pos >= len(oldLines) || oldLines[pos] != content {
					return nil, 0, 0, fmt.Errorf("line %d: the old line is not the same", i)
				}
				pos++
				nOld++
				if line[0] == ' ' {
					out = append(out, content)
					nNew++
				} else {
					deleted++
				}
			case '+':
				out = append(out, content)
				nNew++
				added++
			default:
				return nil, 0, 0, fmt.Errorf("line %d: bad prefix %q", i, line[0])
			}
		}
		if nOld != b || nNew != d {
			return nil, 0, 0, fmt.Errorf("hunk counts -%d +%d, header -%d +%d", nOld, nNew, b, d)
		}
	}
	out = append(out, oldLines[pos:]...)
	return []byte(strings.Join(out, "")), added, deleted, nil
}

func FuzzUnified(f *testing.F) {
	f.Add([]byte("a\nb\nc\n"), []byte("a\nB\nc\n"), uint8(3))
	f.Add([]byte(""), []byte("x"), uint8(0))
	f.Add([]byte("x"), []byte(""), uint8(1))
	f.Add([]byte("a\nb"), []byte("a\nb\n"), uint8(3))
	f.Add([]byte(lines20(nil)), []byte(lines20(map[int]string{2: "", 10: "x\ny\n", 19: "\\ No newline at end of file\n"})), uint8(2))
	f.Add([]byte("1\n1\n1\n2\n"), []byte("2\n1\n1\n1\n"), uint8(0))
	f.Fuzz(func(t *testing.T, old, new []byte, ctx uint8) {
		if len(old) > 1<<16 || len(new) > 1<<16 {
			return
		}
		c := int(ctx % 8)
		hunks, added, deleted := unified(old, new, c)
		if bytes.Equal(old, new) {
			if hunks != nil || added != 0 || deleted != 0 {
				t.Fatalf("equal texts give a diff: %q", hunks)
			}
			return
		}
		got, a, d, err := applyHunks(old, hunks)
		if err != nil {
			t.Fatalf("apply: %v\nhunks:\n%s", err, hunks)
		}
		if !bytes.Equal(got, new) {
			t.Fatalf("apply gives %q, want %q\nhunks:\n%s", got, new, hunks)
		}
		if a != added || d != deleted {
			t.Fatalf("counts +%d -%d, the hunks have +%d -%d", added, deleted, a, d)
		}
	})
}

// fuzzEntries decodes fuzz data into upper entries and file content. Each
// record ends with a newline: a type byte, a flag byte, then the path, a
// NUL and the link target or the file content.
func fuzzEntries(data []byte) *upper {
	u := newUpper()
	types := []string{guestproto.ReviewFile, guestproto.ReviewDirectory, guestproto.ReviewSymlink, guestproto.ReviewWhiteout, guestproto.ReviewOther}
	for _, rec := range bytes.Split(data, []byte("\n")) {
		if len(rec) < 3 {
			continue
		}
		typ := types[int(rec[0])%len(types)]
		flags := rec[1]
		p, rest, _ := strings.Cut(string(rec[2:]), "\x00")
		e := guestproto.ReviewEntry{Path: p, Type: typ, Since: future, RawName: flags&0x04 != 0}
		if flags&0x80 != 0 {
			e.Since = 0
		}
		switch typ {
		case guestproto.ReviewFile:
			e.Mode = []uint32{0o644, 0o755, 0o4755, 0o600}[flags&0x03]
			e.Size = int64(len(rest))
			if flags&0x08 == 0 {
				e.SHA256 = sha(rest)
			}
			e.Redirect = flags&0x10 != 0
			u.data[p] = rest
		case guestproto.ReviewDirectory:
			e.Mode = []uint32{0o755, 0o700, 0o2775, 0o750}[flags&0x03]
			e.Opaque = flags&0x20 != 0
			e.Redirect = flags&0x10 != 0
		case guestproto.ReviewSymlink:
			e.Mode = 0o777
			e.Link = rest
		case guestproto.ReviewOther:
			e.Mode = 0o644
		}
		u.entries = append(u.entries, e)
	}
	return u
}

func FuzzCompare(f *testing.F) {
	h := newHost(f)
	h.file("a", "host a\n", 0o644).file("d/x", "x\n", 0o644).file("d/y", "y\n", 0o755).mkdir("e", 0o755).
		file(".git/HEAD", "ref\n", 0o644).file("Makefile", "all:\n", 0o644)
	outside := filepath.Join(filepath.Dir(h.dir), "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		f.Fatal(err)
	}
	sentinel := filepath.Join(outside, "sentinel")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		f.Fatal(err)
	}
	if !testingWindows() {
		h.link("l", "a").link("out", outside).link("d/up", "..")
	}
	f.Add([]byte("\x00\x00a\x00guest a\n\x01\x20d\n\x00\x01d/z\x00z\n\x03\x00e\n"))
	f.Add([]byte("\x02\x00link\x00../etc\n\x02\x00l2\x00out/sentinel\n\x02\x00l3\x00d/up/a\n"))
	f.Add([]byte("\x01\x00.git\n\x00\x01.git/hooks\x00x\n\x03\x00d\n\x04\x00fifo\n"))
	f.Add([]byte("\x01\x14r?\n\x00\x00r?/f\x00x\n\x00\x08big\x00data\n\x00\x80Makefile\x00evil\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		u := fuzzEntries(data)
		d, err := Compare(context.Background(), u.entries, CompareOptions{Root: h.root, Skip: []string{"e"}, MaxHostWalk: 100})
		if err != nil {
			return
		}
		seen := map[string]bool{}
		for _, c := range d.Changes {
			if _, err := guestproto.CleanReviewPath(c.Path); err != nil {
				t.Fatalf("change path %q: %v", c.Path, err)
			}
			if seen[c.Path] {
				t.Fatalf("two changes of %q", c.Path)
			}
			seen[c.Path] = true
			if under(c.Path, "e") {
				t.Fatalf("change %q under a skip path", c.Path)
			}
			switch c.Kind {
			case KindAdded:
				if c.Old != nil {
					t.Fatalf("added %q has an old side", c.Path)
				}
			case KindDeleted:
				if c.New != nil {
					t.Fatalf("deleted %q has a new side", c.Path)
				}
			case KindModified, KindTypeChanged:
				if c.Old == nil || c.New == nil {
					t.Fatalf("%s %q has no two sides", c.Kind, c.Path)
				}
			default:
				t.Fatalf("change %q has the kind %q", c.Path, c.Kind)
			}
			if gitPath(c.Path) && c.Refused == "" {
				t.Fatalf("change %q in .git is not refused", c.Path)
			}
			if c.New != nil && c.New.Type == TypeSymlink && c.Refused == "" {
				if lexicalAbs(c.New.Link) {
					t.Fatalf("link %q with target %q is not refused", c.Path, c.New.Link)
				}
				resolved := path.Join(path.Dir(c.Path), c.New.Link)
				if resolved == ".." || strings.HasPrefix(resolved, "../") {
					t.Fatalf("link %q with target %q leaves the workspace", c.Path, c.New.Link)
				}
			}
			if c.New != nil && c.New.Type == TypeOther && c.Refused == "" {
				t.Fatalf("other entry %q is not refused", c.Path)
			}
		}
		var buf bytes.Buffer
		if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, PatchOptions{Context: 3}); err != nil {
			return
		}
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") {
				for i := 0; i < len(line); i++ {
					if (line[i] < 0x20 && line[i] != '\t') || line[i] >= 0x7f {
						t.Fatalf("header line %q has the byte %#x", line, line[i])
					}
				}
			}
		}
		if b, err := os.ReadFile(sentinel); err != nil || string(b) != "keep" {
			t.Fatalf("the sentinel changed: %q, %v", b, err)
		}
	})
}

func FuzzReadGuestTar(f *testing.F) {
	list := []guestproto.ReviewEntry{
		{Path: "d", Type: guestproto.ReviewDirectory, Mode: 0o755},
		{Path: "d/f", Type: guestproto.ReviewFile, Mode: 0o644, Size: 2, SHA256: sha("hi")},
		{Path: "l", Type: guestproto.ReviewSymlink, Mode: 0o777, Link: "../sentinel"},
		{Path: "l/x", Type: guestproto.ReviewFile, Mode: 0o644, Size: 1},
	}
	lj, err := json.Marshal(list)
	if err != nil {
		f.Fatal(err)
	}
	stream := makeTar(f,
		tarHeader{hdr: tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o755}},
		tarHeader{hdr: tar.Header{Name: "d/f", Typeflag: tar.TypeReg, Mode: 0o644}, data: "hi"},
		tarHeader{hdr: tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "../sentinel"}},
		tarHeader{hdr: tar.Header{Name: "l/x", Typeflag: tar.TypeReg, Mode: 0o644}, data: "!"},
	)
	f.Add(lj, stream)
	f.Add([]byte(`[{"path":"../x","type":"file","size":1}]`), stream)
	f.Add([]byte(`[{"path":"a","type":"file","mode":420,"size":2}]`), makeTar(f, tarHeader{hdr: tar.Header{Name: "../a", Typeflag: tar.TypeReg, Mode: 0o644}, data: "xx"}))
	f.Fuzz(func(t *testing.T, listJSON, stream []byte) {
		var want []guestproto.ReviewEntry
		if json.Unmarshal(listJSON, &want) != nil || len(want) > 16 {
			return
		}
		base := t.TempDir()
		sentinel := filepath.Join(base, "sentinel")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(base, "root")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		_ = readGuestTar(context.Background(), bytes.NewReader(stream), want, 1<<20, func(e *guestproto.ReviewEntry, r io.Reader) error {
			if _, err := guestproto.CleanReviewPath(e.Path); err != nil {
				t.Fatalf("readGuestTar gave the bad path %q", e.Path)
			}
			p := filepath.FromSlash(e.Path)
			_ = root.MkdirAll(filepath.Dir(p), 0o755)
			switch e.Type {
			case guestproto.ReviewDirectory:
				_ = root.Mkdir(p, 0o755)
			case guestproto.ReviewSymlink:
				_ = root.Symlink(e.Link, p)
			case guestproto.ReviewFile:
				out, err := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
				if err != nil {
					return nil
				}
				_, err = io.Copy(out, r)
				out.Close()
				return err
			}
			return nil
		})
		if b, err := os.ReadFile(sentinel); err != nil || string(b) != "keep" {
			t.Fatalf("the sentinel changed: %q, %v", b, err)
		}
		names, err := os.ReadDir(base)
		if err != nil {
			t.Fatal(err)
		}
		if len(names) != 2 {
			t.Fatalf("the base folder has %d entries", len(names))
		}
	})
}
