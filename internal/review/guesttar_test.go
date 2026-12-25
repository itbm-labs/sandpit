package review

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// tarHeader is one entry of a test tar stream.
type tarHeader struct {
	hdr  tar.Header
	data string
}

// makeTar writes a tar stream of the entries.
func makeTar(t testing.TB, entries ...tarHeader) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		hdr := e.hdr
		hdr.ModTime = time.Unix(1, 0)
		if hdr.Typeflag == tar.TypeReg && hdr.Size == 0 {
			hdr.Size = int64(len(e.data))
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReadGuestTar(t *testing.T) {
	fileE := guestproto.ReviewEntry{Path: "a/f", Type: guestproto.ReviewFile, Mode: 0o644, Size: 5, SHA256: sha("hello")}
	dirE := guestproto.ReviewEntry{Path: "a", Type: guestproto.ReviewDirectory, Mode: 0o755}
	linkE := guestproto.ReviewEntry{Path: "l", Type: guestproto.ReviewSymlink, Mode: 0o777, Link: "a/f"}
	want := []guestproto.ReviewEntry{dirE, fileE, linkE}
	good := []tarHeader{
		{hdr: tar.Header{Name: "a/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "a/f", Typeflag: tar.TypeReg, Mode: 0o644}, data: "hello"},
		{hdr: tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "a/f"}},
	}
	var got []string
	err := readGuestTar(context.Background(), bytes.NewReader(makeTar(t, good...)), want, 100, func(e *guestproto.ReviewEntry, r io.Reader) error {
		b, err := io.ReadAll(r)
		got = append(got, e.Path+"="+string(b))
		return err
	})
	if err != nil {
		t.Fatalf("readGuestTar: %v", err)
	}
	if strings.Join(got, ",") != "a=,a/f=hello,l=" {
		t.Errorf("entries = %q", got)
	}

	// fn need not read the content.
	if err := readGuestTar(context.Background(), bytes.NewReader(makeTar(t, good...)), want, 100, func(*guestproto.ReviewEntry, io.Reader) error { return nil }); err != nil {
		t.Errorf("readGuestTar with no reads: %v", err)
	}

	bad := func(i int, edit func(h *tarHeader)) []tarHeader {
		out := append([]tarHeader(nil), good...)
		edit(&out[i])
		return out
	}
	tests := []struct {
		name    string
		entries []tarHeader
		want    []guestproto.ReviewEntry
		max     int64
		err     string
		changed bool
	}{
		{name: "wrong name", entries: bad(1, func(h *tarHeader) { h.hdr.Name = "a/g" }), err: "not the name"},
		{name: "folder without slash", entries: bad(0, func(h *tarHeader) { h.hdr.Name = "a" }), err: "not the name"},
		{name: "path traversal", entries: bad(1, func(h *tarHeader) { h.hdr.Name = "../a/f" }), err: "not the name"},
		{name: "wrong order", entries: []tarHeader{good[1], good[0], good[2]}, err: "not the name"},
		{name: "missing entry", entries: good[:2], err: "sent 2 of 3"},
		{name: "extra entry", entries: append(append([]tarHeader(nil), good...), good[2]), err: "more than 3"},
		{name: "wrong type", entries: bad(1, func(h *tarHeader) { h.hdr.Typeflag = tar.TypeSymlink; h.hdr.Linkname = "x"; h.data = "" }), changed: true},
		{name: "hard link", entries: bad(1, func(h *tarHeader) { h.hdr.Typeflag = tar.TypeLink; h.hdr.Linkname = "l"; h.data = "" }), changed: true},
		{name: "wrong mode", entries: bad(1, func(h *tarHeader) { h.hdr.Mode = 0o755 }), changed: true},
		{name: "mode with type bits", entries: bad(1, func(h *tarHeader) { h.hdr.Mode = 0o100644 }), changed: true},
		{name: "wrong size", entries: bad(1, func(h *tarHeader) { h.data = "hello!" }), changed: true},
		{name: "wrong content", entries: bad(1, func(h *tarHeader) { h.data = "HELLO" }), changed: true},
		{name: "wrong link", entries: bad(2, func(h *tarHeader) { h.hdr.Linkname = "/etc/passwd" }), changed: true},
		{name: "too large", entries: good, max: 4, err: "larger than 4 bytes"},
		{name: "not a tar stream", entries: nil, err: "sent 0 of 3"},
		{name: "request with a whiteout", entries: good, want: []guestproto.ReviewEntry{{Path: "w", Type: guestproto.ReviewWhiteout}}, err: "not a file"},
		{name: "bad request entry", entries: good, want: []guestproto.ReviewEntry{{Path: "/abs", Type: guestproto.ReviewFile}}, err: "request entry 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := tt.want
			if w == nil {
				w = want
			}
			max := tt.max
			if max == 0 {
				max = 100
			}
			err := readGuestTar(context.Background(), bytes.NewReader(makeTar(t, tt.entries...)), w, max, func(e *guestproto.ReviewEntry, r io.Reader) error {
				_, err := io.ReadAll(r)
				return err
			})
			if err == nil {
				t.Fatal("no error")
			}
			if tt.changed {
				if !errors.Is(err, ErrChanged) {
					t.Errorf("error %v, want ErrChanged", err)
				}
				return
			}
			if !strings.Contains(err.Error(), tt.err) {
				t.Errorf("error %v, want %q", err, tt.err)
			}
		})
	}
}

func TestReadGuestTarNoHash(t *testing.T) {
	// A file after the hash limit of the guest has no SHA-256, so
	// readGuestTar checks only its size.
	e := guestproto.ReviewEntry{Path: "big", Type: guestproto.ReviewFile, Mode: 0o600, Size: 3}
	stream := makeTar(t, tarHeader{hdr: tar.Header{Name: "big", Typeflag: tar.TypeReg, Mode: 0o600}, data: "abc"})
	err := readGuestTar(context.Background(), bytes.NewReader(stream), []guestproto.ReviewEntry{e}, 10, func(_ *guestproto.ReviewEntry, r io.Reader) error {
		b, err := io.ReadAll(r)
		if string(b) != "abc" {
			t.Errorf("content %q", b)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadGuestTarTruncated(t *testing.T) {
	e := guestproto.ReviewEntry{Path: "f", Type: guestproto.ReviewFile, Mode: 0o644, Size: 1000, SHA256: sha(strings.Repeat("x", 1000))}
	stream := makeTar(t, tarHeader{hdr: tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644}, data: strings.Repeat("x", 1000)})
	stream = stream[:512+600]
	err := readGuestTar(context.Background(), bytes.NewReader(stream), []guestproto.ReviewEntry{e}, 2000, func(_ *guestproto.ReviewEntry, r io.Reader) error {
		_, err := io.ReadAll(r)
		return err
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("error %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestReadGuestTarContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e := guestproto.ReviewEntry{Path: "f", Type: guestproto.ReviewFile, Mode: 0o644, Size: 1}
	stream := makeTar(t, tarHeader{hdr: tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644}, data: "x"})
	err := readGuestTar(ctx, bytes.NewReader(stream), []guestproto.ReviewEntry{e}, 10, func(*guestproto.ReviewEntry, io.Reader) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want context.Canceled", err)
	}
}

func TestForEachContentBatches(t *testing.T) {
	needUnix(t)
	h := newHost(t)
	u := newUpper()
	n := guestproto.MaxReviewGetPaths + 5
	for i := 0; i < n; i++ {
		u.file("f"+strconv.Itoa(i), "x\n", 0o644)
	}
	u.dir("zdir", 0o755)
	d := compare(t, h, u, CompareOptions{})
	f := &fetcher{u: u}
	var buf bytes.Buffer
	if err := WritePatch(context.Background(), &buf, d, h.root, f, PatchOptions{Context: 3}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 || len(f.calls[0]) != guestproto.MaxReviewGetPaths || len(f.calls[1]) != 5 {
		t.Errorf("fetch calls with %d paths", len(f.calls))
	}
	if got := strings.Count(buf.String(), "diff --git "); got != n {
		t.Errorf("the patch has %d parts, want %d", got, n)
	}
}

// failReader gives data, then the error err.
type failReader struct {
	data []byte
	err  error
}

func (r *failReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestReadGuestTarStreamErrorIsClean(t *testing.T) {
	e := guestproto.ReviewEntry{Path: "f", Type: guestproto.ReviewFile, Mode: 0o644, Size: 1000}
	stream := makeTar(t, tarHeader{hdr: tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644}, data: strings.Repeat("x", 1000)})
	cause := errors.New("guest says \x1b[2J\u202ehello")
	for _, cut := range []int{100, 512 + 100} {
		r := &failReader{data: stream[:cut], err: cause}
		err := readGuestTar(context.Background(), r, []guestproto.ReviewEntry{e}, 2000, func(_ *guestproto.ReviewEntry, r io.Reader) error {
			_, err := io.ReadAll(r)
			return err
		})
		if !errors.Is(err, cause) {
			t.Fatalf("cut %d: error %v does not wrap the cause", cut, err)
		}
		if strings.ContainsAny(err.Error(), "\x1b\u202e") {
			t.Errorf("cut %d: error %q has control characters", cut, err)
		}
	}
}
