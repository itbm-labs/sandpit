package savelayer

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"
	"time"
)

// fuzzOptions are the options of FuzzFilter: a scanner, all scrubbers, an
// exclusion and small limits.
func fuzzOptions(f *testing.F) Options {
	ca := newTestCA(f, "Sandpit Local CA fuzz")
	s, _ := testScanner()
	return Options{
		Exclude: []string{"/tmp", "home/agent/.bash_history"},
		Scrubbers: []Scrubber{
			CABundleScrubber([][]byte{ca.der}),
			GitIdentityScrubber("/home/agent", "Host User", "host@example.com"),
			MarkerFileScrubber("/etc/marker", "# sandpit-init"),
		},
		Scanner:    s,
		MaxBytes:   1 << 20,
		MaxEntries: 2000,
	}
}

// allowedPAX are the PAX records that the output can have: the record
// that Filter keeps, and the records that the tar writer makes.
var allowedPAX = map[string]bool{
	paxCapability: true, "path": true, "linkpath": true, "size": true, "mtime": true, "uid": true, "gid": true,
}

// fuzzNames are the path elements of scriptTar.
var fuzzNames = []string{
	"a", "b", "etc", "ssl", "certs", "home", "agent", "tmp", ".wh.a", ".wh..wh..opq", ".wh..wh.plnk", ".wh..",
	"..", ".", "", ".gitconfig", "ca-certificates.crt", "sandpit.pem", "marker", "é", "\xff", "x y", "a\x1b",
	".bash_history", "sk-ant-sandpit-" + alnum32,
}

// scriptTar makes a tar stream from a fuzz script, so that the fuzzer
// does not need to find valid tar checksums. The tar writer refuses some
// headers; scriptTar skips them.
func scriptTar(script []byte, bodies []string) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	var written []string
	type patch struct {
		at  int
		val byte
	}
	var patches []patch
	i := 0
	next := func() byte {
		if i >= len(script) {
			return 0
		}
		b := script[i]
		i++
		return b
	}
	for n := 0; i < len(script) && n < 100; n++ {
		op := next()
		if op%11 == 10 {
			// Change one byte of the stream, so that the reader of
			// Filter sees broken headers too.
			patches = append(patches, patch{int(next())<<8 | int(next()), next()})
			continue
		}
		var parts []string
		for range int(next()%4) + 1 {
			parts = append(parts, fuzzNames[int(next())%len(fuzzNames)])
		}
		name := strings.Join(parts, "/")
		h := &tar.Header{Name: name, Mode: int64(next()) << 3, Uid: int(next()), ModTime: time.Unix(int64(next())*999, 0)}
		body := ""
		switch op % 10 {
		case 0, 1:
			h.Typeflag = tar.TypeReg
			body = bodies[int(next())%len(bodies)]
		case 2:
			h.Typeflag = tar.TypeDir
			if next()%2 == 0 {
				h.Name += "/"
			}
		case 3:
			h.Typeflag = tar.TypeSymlink
			h.Linkname = fuzzNames[int(next())%len(fuzzNames)]
		case 4:
			h.Typeflag = tar.TypeLink
			if len(written) > 0 {
				h.Linkname = written[int(next())%len(written)]
			} else {
				h.Linkname = name
			}
		case 5:
			h.Typeflag = tar.TypeFifo
		case 6:
			h.Typeflag = tar.TypeChar
		case 7:
			h.Typeflag = tar.TypeReg
			h.PAXRecords = map[string]string{paxCapability: capability()[:4+int(next())%17]}
		case 8:
			h.Typeflag = tar.TypeReg
			h.PAXRecords = map[string]string{"SCHILY.xattr.user.x": "v", "comment": string(script[min(i, len(script)):])}
		case 9:
			h.Typeflag = tar.TypeReg
		}
		h.Size = int64(len(body))
		if tw.WriteHeader(h) != nil {
			continue
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			break
		}
		written = append(written, name)
	}
	tw.Close()
	b := buf.Bytes()
	for _, p := range patches {
		if len(b) > 0 {
			b[p.at%len(b)] = p.val
		}
	}
	return b
}

func FuzzFilter(f *testing.F) {
	o := fuzzOptions(f)
	ca := newTestCA(f, "seed")
	_, ph := testScanner()
	bodies := []string{
		"", "data", "# BEGIN Sandpit CA\n" + ca.pem + "# END Sandpit CA\n", ca.pem, "[user]\n\tname = Host User\n",
		"# sandpit-init\n", "key=" + ph + "\n", strings.Repeat("z", 2000) + ph,
	}
	// Few and small raw seeds: the minimiser of the fuzzer is slow on
	// large inputs. The script seeds give the other entry types.
	f.Add(true, mkTar(f, reg("etc/a", "x"), hardlink("etc/h", "etc/a")))
	f.Add(true, rawEntry("../x", tar.TypeReg)[:512])
	f.Add(false, []byte("\x02\x01\x02\x00\x10\x00\x00\x01\x00\x00\x00\x00\x00\x02\x04\x01\x02\x05\x00\x00\x00\x03"))
	f.Add(false, []byte("\x00\x02\x03\x04\x05\x06\x07\x02\x09\x02\x01\x0f\x10\x11\x12\x13\x14\x15"))
	f.Fuzz(func(t *testing.T, raw bool, in []byte) {
		if !raw {
			in = scriptTar(in, bodies)
		}
		var out bytes.Buffer
		res, err := Filter(context.Background(), bytes.NewReader(in), &out, o)
		if err != nil {
			if strings.Contains(err.Error(), alnum32) {
				t.Fatalf("the error has a value: %v", err)
			}
			if errors.Is(err, ErrFindings) && len(res.Findings) == 0 {
				t.Fatal("ErrFindings with no findings")
			}
			return
		}
		if res.Bytes != int64(out.Len()) {
			t.Fatalf("Bytes = %d, output has %d", res.Bytes, out.Len())
		}
		got := readTar(t, out.Bytes())
		if int64(len(got)) != res.Entries {
			t.Fatalf("Entries = %d, output has %d", res.Entries, len(got))
		}
		for _, e := range got {
			h := e.hdr
			name := strings.TrimSuffix(h.Name, "/")
			if name == "" || name == "." || path.Clean(name) != name || strings.HasPrefix(name, "/") ||
				name == ".." || strings.HasPrefix(name, "../") || (h.Name != name) != (h.Typeflag == tar.TypeDir) {
				t.Fatalf("bad name %q of type %q", h.Name, h.Typeflag)
			}
			if !slices.Contains([]byte{tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink, tar.TypeFifo}, h.Typeflag) {
				t.Fatalf("type %q of %q", h.Typeflag, h.Name)
			}
			for k := range h.PAXRecords {
				if !allowedPAX[k] {
					t.Fatalf("PAX record %q of %q", k, h.Name)
				}
			}
			if h.Mode&^0o7777 != 0 || h.Uname != "" || h.Gname != "" {
				t.Fatalf("header of %q: %+v", h.Name, h)
			}
		}
		// Filter keeps its own output.
		var out2 bytes.Buffer
		if _, err := Filter(context.Background(), bytes.NewReader(out.Bytes()), &out2, o); err != nil {
			t.Fatalf("the output does not pass Filter: %v", err)
		}
		if !bytes.Equal(out.Bytes(), out2.Bytes()) {
			t.Fatal("Filter changed its own output")
		}
	})
}

func FuzzScanner(f *testing.F) {
	f.Add([]byte("xx sk-ant-sandpit-"+alnum32+" yy"), []byte("secret-value-1234"), []byte("pre"), uint8(3), uint16(7))
	f.Add([]byte("abc secret-value-1234 def"), []byte("secret-value-1234"), []byte("ab"), uint8(0), uint16(1))
	f.Add([]byte("preXYZ preXYZW"), []byte("q"), []byte("pre"), uint8(3), uint16(2))
	f.Add([]byte(strings.Repeat("a", 100)), []byte(strings.Repeat("a", 16)), []byte("aaaaaaa"), uint8(5), uint16(13))
	f.Fuzz(func(t *testing.T, data, p1, p2 []byte, alnum uint8, split uint16) {
		if len(data) > 1<<16 || len(p1) > 300 || len(p2) > 300 {
			return
		}
		pats := append([]Pattern{
			{Name: "p1", Value: p1},
			{Name: "p2", Value: p2, Alnum: int(alnum % 40)},
		}, generic()...)
		s := NewScanner(pats)
		want := naiveFind(pats, data)
		if got := s.Find(data); !slices.Equal(got, want) {
			t.Fatalf("Find = %q, want %q", got, want)
		}
		if got := streamFind(s, data, int(split%97)+1, int(split)+1); !slices.Equal(got, want) {
			t.Fatalf("stream = %q, want %q", got, want)
		}
	})
}
