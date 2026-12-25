package mcpserve

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// tarOf returns a tar stream with the headers and the data of each entry.
func tarOf(t testing.TB, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		hdr := e.hdr
		if hdr.Typeflag == tar.TypeReg && hdr.Size == 0 {
			hdr.Size = int64(len(e.data))
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type tarEntry struct {
	hdr  tar.Header
	data []byte
}

func regFile(name string, mode int64, data string) tarEntry {
	return tarEntry{hdr: tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, ModTime: time.Unix(1700000000, 0)}, data: []byte(data)}
}

func TestFileRead(t *testing.T) {
	h := newHarness(t, Options{})
	h.addRunning("sb")
	h.fake.Lock()
	h.fake.Files = map[string][]byte{
		"sb:/etc/motd":   tarOf(t, regFile("motd", 0o644, "hello\r\n\x1b[31mworld\u202e\n")),
		"sb:/bin/tool":   tarOf(t, regFile("tool", 0o755, "\x7fELF\x00\x01")),
		"sb:/big":        tarOf(t, regFile("big", 0o600, strings.Repeat("a", 2000)+"€")),
		"sb:/euro":       tarOf(t, regFile("euro", 0o600, "ab€")),
		"sb:/etc":        tarOf(t, tarEntry{hdr: tar.Header{Typeflag: tar.TypeDir, Name: "etc", Mode: 0o755}}),
		"sb:/link":       tarOf(t, tarEntry{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: "link", Linkname: "/nowhere"}}),
		"sb:/global":     tarOf(t, tarEntry{hdr: tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "g", PAXRecords: map[string]string{"comment": "x"}}}, regFile("global", 0o644, "after")),
		"sb:/bad-utf8":   tarOf(t, regFile("bad-utf8", 0o644, "a\xffb")),
		"sb:/empty-tar":  {},
		"sb:/short-data": shortTar(t),
	}
	h.fake.Unlock()

	var out fileReadOut
	h.call("file_read", map[string]any{"name": "sb", "path": "/etc/motd"}, &out)
	if out.Content != "hello\r\n\uFFFD[31mworld\uFFFD\n" || out.Replaced != 2 || out.Size != 21 || out.Mode != "0644" || out.Encoding != "text" || out.Truncated {
		t.Errorf("motd = %+v", out)
	}
	if out.ModTime != "2023-11-14T22:13:20Z" {
		t.Errorf("mod_time = %q", out.ModTime)
	}
	h.call("file_read", map[string]any{"name": "sb", "path": "/bin/tool", "encoding": "base64"}, &out)
	if b, _ := base64.StdEncoding.DecodeString(out.Content); string(b) != "\x7fELF\x00\x01" || out.Mode != "0755" {
		t.Errorf("tool = %+v", out)
	}
	// The cut drops the incomplete euro sign.
	h.call("file_read", map[string]any{"name": "sb", "path": "/big", "max_bytes": 2001}, &out)
	if !out.Truncated || out.Size != 2003 || out.Content != strings.Repeat("a", 2000) {
		t.Errorf("big = truncated %v, size %d, %d bytes", out.Truncated, out.Size, len(out.Content))
	}
	h.call("file_read", map[string]any{"name": "sb", "path": "/euro"}, &out)
	if out.Content != "ab€" {
		t.Errorf("euro = %q", out.Content)
	}
	h.call("file_read", map[string]any{"name": "sb", "path": "/global"}, &out)
	if out.Content != "after" {
		t.Errorf("global = %q", out.Content)
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"name": "sb", "path": "/bin/tool"}, "not UTF-8 text"},
		{map[string]any{"name": "sb", "path": "/bad-utf8"}, "not UTF-8 text"},
		{map[string]any{"name": "sb", "path": "/etc"}, "folder"},
		{map[string]any{"name": "sb", "path": "/link"}, "symbolic link"},
		{map[string]any{"name": "sb", "path": "/empty-tar"}, "no such file"},
		{map[string]any{"name": "sb", "path": "/short-data"}, "bad tar stream"},
		{map[string]any{"name": "sb", "path": "/missing"}, "no such file"},
		{map[string]any{"name": "sb", "path": "relative"}, "absolute path"},
		{map[string]any{"name": "sb", "path": ""}, "path is required"},
		{map[string]any{"name": "sb", "path": "/etc/motd", "encoding": "hex"}, "encoding must be"},
		{map[string]any{"name": "sb", "path": "/etc/motd", "max_bytes": maxReadBytes + 1}, "max_bytes must be"},
	} {
		msg := h.callErr("file_read", tc.args)
		if !strings.Contains(msg, tc.want) {
			t.Errorf("file_read %v: error %q, want %q", tc.args, msg, tc.want)
		}
	}
}

// shortTar returns a tar stream whose file has less data than its header
// tells.
func shortTar(t *testing.T) []byte {
	b := tarOf(t, regFile("f", 0o644, strings.Repeat("x", 1000)))
	return b[:512+100]
}

func TestFileWrite(t *testing.T) {
	h := newHarness(t, Options{})
	h.addRunning("sb")
	h.fake.Lock()
	h.fake.Files = map[string][]byte{
		"sb:/work/dir": tarOf(t, tarEntry{hdr: tar.Header{Typeflag: tar.TypeDir, Name: "dir", Mode: 0o755}}),
		"sb:/work/old": tarOf(t, regFile("old", 0o644, "old")),
	}
	h.fake.Unlock()

	var out fileWriteOut
	h.call("file_write", map[string]any{"name": "sb", "path": "/work/./new.txt", "content": "hello\n"}, &out)
	if out.Path != "/work/new.txt" || out.Bytes != 6 || out.Mode != "0644" {
		t.Errorf("result = %+v", out)
	}
	h.call("file_write", map[string]any{"name": "sb", "path": "/work/old", "content": base64.StdEncoding.EncodeToString([]byte{0, 1, 2}), "encoding": "base64", "mode": "0755"}, &out)
	if out.Bytes != 3 || out.Mode != "0755" {
		t.Errorf("result = %+v", out)
	}
	h.call("file_write", map[string]any{"name": "sb", "path": "/a/b/c.txt", "content": "deep", "parents": true}, &out)

	h.fake.Lock()
	puts := slices.Clone(h.fake.Puts)
	h.fake.Unlock()
	if len(puts) != 3 {
		t.Fatalf("got %d puts, want 3", len(puts))
	}
	for i, want := range []struct {
		into, name, data string
		mode             int64
	}{
		{"/work", "new.txt", "hello\n", 0o644},
		{"/work", "old", "\x00\x01\x02", 0o755},
		{"/", "a/b/c.txt", "deep", 0o644},
	} {
		p := puts[i]
		if p.Path != want.into || p.Sandbox != "sb" {
			t.Errorf("put %d: sandbox %q, folder %q, want sb and %q", i, p.Sandbox, p.Path, want.into)
		}
		tr := tar.NewReader(bytes.NewReader(p.Tar))
		hdr, err := tr.Next()
		if err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
		data, _ := io.ReadAll(tr)
		if hdr.Name != want.name || hdr.Mode != want.mode || hdr.Typeflag != tar.TypeReg || string(data) != want.data {
			t.Errorf("put %d: %s mode %o type %c data %q", i, hdr.Name, hdr.Mode, hdr.Typeflag, data)
		}
		if _, err := tr.Next(); err != io.EOF {
			t.Errorf("put %d: more than one entry", i)
		}
	}

	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"name": "sb", "path": "/work/dir", "content": "x"}, "is a folder"},
		{map[string]any{"name": "sb", "path": "/", "content": "x"}, "not the root folder"},
		{map[string]any{"name": "sb", "path": "rel", "content": "x"}, "absolute path"},
		{map[string]any{"name": "sb", "path": "/x", "content": "x", "mode": "999"}, "mode must be"},
		{map[string]any{"name": "sb", "path": "/x", "content": "x", "mode": "01777"}, "mode must be"},
		{map[string]any{"name": "sb", "path": "/x", "content": "!!", "encoding": "base64"}, "not valid base64"},
		{map[string]any{"name": "sb", "path": "/x", "content": strings.Repeat("x", maxWriteBytes+1)}, "more than"},
		{map[string]any{"name": "gone", "path": "/x", "content": "x"}, "not found"},
	} {
		msg := h.callErr("file_write", tc.args)
		if !strings.Contains(msg, tc.want) {
			t.Errorf("file_write %v: error %.200q, want %q", tc.args, msg, tc.want)
		}
	}
	h.fake.Lock()
	n := len(h.fake.Puts)
	h.fake.Unlock()
	if n != 3 {
		t.Errorf("got %d puts after the refused writes, want 3", n)
	}
}

func TestReadOneFile(t *testing.T) {
	data := tarOf(t, regFile("f", 0o640, "0123456789"))
	f, err := readOneFile(bytes.NewReader(data), 4)
	if err != nil || string(f.data) != "0123" || f.size != 10 || !f.truncated || f.mode != 0o640 {
		t.Errorf("limit 4: %+v, %v", f, err)
	}
	f, err = readOneFile(bytes.NewReader(data), 10)
	if err != nil || string(f.data) != "0123456789" || f.truncated {
		t.Errorf("limit 10: %+v, %v", f, err)
	}
	if _, err := readOneFile(bytes.NewReader(data), 0); err == nil {
		t.Error("limit 0 accepted")
	}
	var globals []tarEntry
	for range maxTarSkip + 1 {
		globals = append(globals, tarEntry{hdr: tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "g", PAXRecords: map[string]string{"comment": "x"}}})
	}
	many := tarOf(t, append(globals, regFile("f", 0o644, "x"))...)
	if _, err := readOneFile(bytes.NewReader(many), 10); err == nil || !strings.Contains(err.Error(), "too many global headers") {
		t.Errorf("many global headers: %v", err)
	}
	if _, err := readOneFile(strings.NewReader("not a tar stream at all, but long enough to fill a header block? no"), 10); err == nil {
		t.Error("a bad stream was accepted")
	}
	fifo := tarOf(t, tarEntry{hdr: tar.Header{Typeflag: tar.TypeFifo, Name: "p"}})
	if _, err := readOneFile(bytes.NewReader(fifo), 10); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("fifo: %v", err)
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]int64{"644": 0o644, "0644": 0o644, "0o755": 0o755, "0": 0, "0777": 0o777, " 600 ": 0o600} {
		got, err := parseMode(in)
		if err != nil || got != want {
			t.Errorf("parseMode(%q) = %o, %v, want %o", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0o", "888", "1777", "-1", "rwx", "0x1ff"} {
		if got, err := parseMode(in); err == nil {
			t.Errorf("parseMode(%q) = %o, want an error", in, got)
		}
	}
}

func TestCheckGuestPath(t *testing.T) {
	for in, want := range map[string]string{"/a/b": "/a/b", "/a/../b": "/b", "/a/./b/": "/a/b", "//x": "/x", "/": "/"} {
		got, err := checkGuestPath(in)
		if err != nil || got != want {
			t.Errorf("checkGuestPath(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "a", "./a", "/a\x00b", "/" + strings.Repeat("a", maxGuestPath)} {
		if _, err := checkGuestPath(in); err == nil {
			t.Errorf("checkGuestPath(%q) accepted a bad path", in)
		}
	}
}

// TestErrorTextIsClean checks that an error text from the daemon, which
// can hold untrusted text, has no control characters.
func TestErrorTextIsClean(t *testing.T) {
	h := newHarness(t, Options{})
	h.addRunning("sb")
	msg := h.callErr("file_read", map[string]any{"name": "sb", "path": "/a\nb\x1b[2J\u202ec"})
	if !strings.Contains(msg, "no such file") || strings.ContainsAny(msg, "\n\x1b\u202e") {
		t.Errorf("error = %q", msg)
	}
}
