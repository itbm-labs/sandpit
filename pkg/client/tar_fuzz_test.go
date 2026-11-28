package client

import (
	"archive/tar"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fuzzDirs makes <tmp>/dst, <tmp>/outside with a file, and the link
// dst/pre -> outside, which the user made before the copy.
func fuzzDirs(t *testing.T) (dst, outside string) {
	t.Helper()
	dst, outside = sandboxDirs(t)
	if err := os.Symlink(outside, filepath.Join(dst, "pre")); err != nil {
		t.Fatal(err)
	}
	return dst, outside
}

// checkTree checks the invariants of ExtractTar after any input.
func checkTree(t *testing.T, dst, outside string) {
	t.Helper()
	checkOutsideUnchanged(t, outside)
	realDst, err := filepath.EvalSymlinks(dst)
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == filepath.Join(dst, "pre") {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		m := fi.Mode()
		if m&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			t.Errorf("%s has mode %v", p, m)
		}
		if m&(fs.ModeDevice|fs.ModeCharDevice|fs.ModeNamedPipe|fs.ModeSocket) != 0 {
			t.Errorf("%s is a special file: %v", p, m)
		}
		if m&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if filepath.IsAbs(target) {
				t.Errorf("%s -> %s is absolute", p, target)
			}
			lex := filepath.Join(filepath.Dir(p), target)
			if rel, err := filepath.Rel(dst, lex); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				t.Errorf("%s -> %s points out of dst", p, target)
			}
			if res, err := filepath.EvalSymlinks(p); err == nil {
				if rel, err := filepath.Rel(realDst, res); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					t.Errorf("%s resolves to %s, out of dst", p, res)
				}
			}
		}
		// Make folders writable again so that t.TempDir can remove them.
		if d.IsDir() && m&fs.ModeSymlink == 0 {
			_ = os.Chmod(p, 0o755)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seedTars(f *testing.F) {
	seeds := [][]entry{
		{{name: "a/", typ: tar.TypeDir}, {name: "a/b", typ: tar.TypeReg, body: "x"}},
		{{name: "../x", typ: tar.TypeReg, body: "x"}},
		{{name: "/abs", typ: tar.TypeReg, body: "x"}},
		{{name: "l", typ: tar.TypeSymlink, link: "../outside"}, {name: "l/secret", typ: tar.TypeReg, body: "evil"}},
		{{name: "l", typ: tar.TypeSymlink, link: "."}, {name: "l/x", typ: tar.TypeReg, body: "x"}},
		{{name: "pre/secret", typ: tar.TypeReg, body: "evil"}},
		{{name: "h", typ: tar.TypeLink, link: "pre/secret"}},
		{{name: "a/", typ: tar.TypeDir}, {name: "a/x", typ: tar.TypeSymlink, link: "../b"}, {name: "l", typ: tar.TypeSymlink, link: "a/x/../.."}},
		{{name: "s", typ: tar.TypeReg, body: "x", mode: 0o7777}},
		{{name: "dev", typ: tar.TypeChar}},
	}
	for _, s := range seeds {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, e := range s {
			mode := e.mode
			if mode == 0 {
				mode = 0o644
			}
			hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: mode, Linkname: e.link}
			if e.typ == tar.TypeReg {
				hdr.Size = int64(len(e.body))
			}
			_ = tw.WriteHeader(hdr)
			_, _ = tw.Write([]byte(e.body))
		}
		_ = tw.Close()
		f.Add(buf.Bytes())
	}
}

// FuzzExtractTar extracts any byte stream. ExtractTar must never write out
// of the target folder, follow a link out of it, or make a special file.
//
// A tar stream has 512-byte blocks, so the inputs are large and the
// minimization of an input takes a long time. Use a short minimization:
//
//	go test -run '^$' -fuzz '^FuzzExtractTar$' -fuzzminimizetime 100x ./pkg/client
func FuzzExtractTar(f *testing.F) {
	seedTars(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		dst, outside := fuzzDirs(t)
		_ = ExtractTar(bytes.NewReader(data), dst, ExtractOptions{MaxBytes: 1 << 20, MaxEntries: 256})
		checkTree(t, dst, outside)
		_ = ExtractTar(bytes.NewReader(data), dst, ExtractOptions{MaxBytes: 1 << 20, MaxEntries: 256, OnRefused: func(*UnsafeEntryError) error { return nil }})
		checkTree(t, dst, outside)
	})
}

// FuzzExtractTarEntries builds a valid tar stream from a script, so that the
// fuzzer reaches the checks of ExtractTar and not only the tar reader. Each
// line is "<type>|<name>|<link>|<body>" with type f (file), d (folder), s
// (symbolic link), h (hard link), c (device) or p (FIFO).
func FuzzExtractTarEntries(f *testing.F) {
	f.Add("d|a/||\nf|a/b||hello\ns|a/l|b|\nh|c|a/b|")
	f.Add("s|l|../outside|\nf|l/secret||evil")
	f.Add("s|x|.|\nf|x/y||z")
	f.Add("f|pre/secret||evil")
	f.Add("d|a||\ns|a/x|../b|\ns|l|a/x/../..|\nf|l/outside/secret||evil")
	f.Add("s|a|sub|\nd|sub||\ns|sub/b|..|\nf|a/b/c||x")
	f.Add("f|f||1\ns|l|f|\nf|l||2\nh|m|l|")
	f.Fuzz(func(t *testing.T, script string) {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for i, line := range strings.Split(script, "\n") {
			if i > 64 {
				break
			}
			parts := strings.SplitN(line, "|", 4)
			for len(parts) < 4 {
				parts = append(parts, "")
			}
			hdr := &tar.Header{Name: parts[1], Linkname: parts[2], Mode: 0o644}
			switch parts[0] {
			case "f":
				hdr.Typeflag, hdr.Size = tar.TypeReg, int64(len(parts[3]))
			case "d":
				hdr.Typeflag, hdr.Mode = tar.TypeDir, 0o755
			case "s":
				hdr.Typeflag = tar.TypeSymlink
			case "h":
				hdr.Typeflag = tar.TypeLink
			case "c":
				hdr.Typeflag = tar.TypeChar
			case "p":
				hdr.Typeflag = tar.TypeFifo
			default:
				continue
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return
			}
			if hdr.Typeflag == tar.TypeReg {
				if _, err := tw.Write([]byte(parts[3])); err != nil {
					return
				}
			}
		}
		if err := tw.Close(); err != nil {
			return
		}
		dst, outside := fuzzDirs(t)
		_ = ExtractTar(bytes.NewReader(buf.Bytes()), dst, ExtractOptions{OnRefused: func(*UnsafeEntryError) error { return nil }})
		checkTree(t, dst, outside)
		_ = ExtractTar(bytes.NewReader(buf.Bytes()), dst, ExtractOptions{Rename: "."})
		checkTree(t, dst, outside)
	})
}
