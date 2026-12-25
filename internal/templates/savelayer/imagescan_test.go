package savelayer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

const imageSecret = `s3cr3t"&value-1234`

func imageTar(t testing.TB, entries ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, h := range entries {
		body := h.Uname // the content of the test entry
		h.Uname, h.Size, h.Mode = "", int64(len(body)), 0o644
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gzipped(t testing.TB, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestImageScannerBracketName checks a layer whose first name looks like the
// start of a JSON document, as the routes of web frameworks do.
func TestImageScannerBracketName(t *testing.T) {
	sc := NewScanner([]Pattern{{Name: "the secret", Value: []byte(imageSecret)}})
	for _, name := range []string{"[id].js", "{x}.txt"} {
		s := NewImageScanner(sc, 0)
		blob := imageTar(t, tar.Header{Name: name, Uname: "x " + imageSecret})
		if err := s.Blob(context.Background(), "a layer", bytes.NewReader(blob)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r := s.Result(); len(r.Findings) != 1 || r.Findings[0].Path != "/"+name {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// TestImageScanner checks that the scanner finds a pattern in each part of
// an image, in each compression, and that a finding never has the value.
func TestImageScanner(t *testing.T) {
	sc := NewScanner([]Pattern{{Name: "the secret", Value: []byte(imageSecret)}})
	dirty := imageTar(t,
		tar.Header{Name: "etc/clean", Uname: "nothing"},
		tar.Header{Name: "etc/token", Uname: strings.Repeat("x", 100<<10) + imageSecret + "\n"},
		tar.Header{Name: "home/" + imageSecret},
		tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/" + imageSecret},
		tar.Header{Name: "attr", PAXRecords: map[string]string{"SCHILY.xattr.user.k": imageSecret}},
	)
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, blob := range map[string][]byte{"tar": dirty, "gzip": gzipped(t, dirty), "zstd": enc.EncodeAll(dirty, nil)} {
		s := NewImageScanner(sc, 0)
		if err := s.Blob(context.Background(), "a layer", bytes.NewReader(blob)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r := s.Result()
		if r.Entries != 5 || r.FindingFiles != 4 || len(r.Findings) != 4 {
			t.Errorf("%s: %+v", name, r)
		}
		kinds := map[string]string{}
		for _, f := range r.Findings {
			kinds[f.Kind] = f.Path
			if f.Name != "the secret" || strings.Contains(f.Path, "value-1234") {
				t.Errorf("%s: finding %+v", name, f)
			}
		}
		if kinds[FindingContent] != "/etc/token" || kinds[FindingLink] != "/link" || kinds[FindingXattr] != "/attr" || kinds[FindingName] != "/home/"+HiddenName {
			t.Errorf("%s: findings %v", name, kinds)
		}
	}

	// The config has the environment and the build steps. JSON escapes the
	// value.
	for _, doc := range []string{`{"config":{"Env":["A=s3cr3t\"\u0026value-1234"]}}`, `{"history":[{"created_by":"RUN echo s3cr3t\"&value-1234"}]}`} {
		s := NewImageScanner(sc, 0)
		if err := s.Blob(context.Background(), "the image config", strings.NewReader(doc)); err != nil {
			t.Fatal(err)
		}
		if r := s.Result(); len(r.Findings) != 1 || r.Findings[0].Path != "the image config" {
			t.Errorf("%s: %+v", doc, r)
		}
	}
	s := NewImageScanner(sc, 0)
	if err := s.Blob(context.Background(), "x", bytes.NewReader(gzipped(t, imageTar(t, tar.Header{Name: "a", Uname: "b"})))); err != nil || len(s.Result().Findings) != 0 {
		t.Errorf("a clean layer: %v %+v", err, s.Result())
	}
}

// TestImageScannerFailsClosed checks that a blob that the scanner cannot
// read is an error, not a clean result.
func TestImageScannerFailsClosed(t *testing.T) {
	sc := NewScanner([]Pattern{{Name: "the secret", Value: []byte(imageSecret)}})
	big := gzipped(t, imageTar(t, tar.Header{Name: "zeros", Uname: strings.Repeat("\x00", 3<<20)}))
	layer := gzipped(t, imageTar(t, tar.Header{Name: "a", Uname: strings.Repeat("abc", 1000)}))
	for name, c := range map[string]struct {
		blob []byte
		want error
	}{
		"not a tar":   {[]byte(strings.Repeat("no tar ", 200)), ErrInvalid},
		"cut gzip":    {layer[:len(layer)/2], ErrInvalid},
		"bad JSON":    {[]byte(`{"a":`), ErrInvalid},
		"a gzip bomb": {big, ErrLimit},
	} {
		s := NewImageScanner(sc, 1<<20)
		if err := s.Blob(context.Background(), "x", bytes.NewReader(c.blob)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// The limit is for all blobs together.
	s := NewImageScanner(sc, 25<<10)
	var err error
	for range 10 {
		if err = s.Blob(context.Background(), "x", bytes.NewReader(layer)); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrLimit) {
		t.Errorf("10 blobs: %v, want ErrLimit", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := NewImageScanner(sc, 0).Blob(ctx, "x", bytes.NewReader(layer)); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled scan: %v", err)
	}
}

// FuzzImageScanner gives the scanner untrusted blobs: it must not crash or
// read more than its limit, and a finding never has control characters or
// the value.
func FuzzImageScanner(f *testing.F) {
	layer := imageTar(f, tar.Header{Name: "etc/token", Uname: imageSecret})
	f.Add(layer)
	f.Add(gzipped(f, layer))
	f.Add([]byte(`{"a":["b"]}`))
	f.Add([]byte{0x28, 0xb5, 0x2f, 0xfd, 0})
	sc := NewScanner([]Pattern{{Name: "the secret", Value: []byte(imageSecret)}})
	f.Fuzz(func(t *testing.T, b []byte) {
		const limit = 1 << 20
		s := NewImageScanner(sc, limit)
		_ = s.Blob(context.Background(), "the config", bytes.NewReader(b))
		r := s.Result()
		if r.Bytes > limit+1 {
			t.Fatalf("read %d bytes", r.Bytes)
		}
		for _, fd := range r.Findings {
			if strings.ContainsAny(fd.Path, "\n\r\x1b\x00") {
				t.Fatalf("path %q", fd.Path)
			}
		}
	})
}
