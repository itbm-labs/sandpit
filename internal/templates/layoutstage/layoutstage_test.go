package layoutstage

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/itbm-labs/sandpit/internal/hosttest"
)

// file is a file of a test layout.
type file struct {
	name string
	data []byte
}

// testLayout is a small OCI image layout.
type testLayout struct {
	files []file
	// digest is the digest of the image manifest.
	digest string
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func blobName(b []byte) string { return BlobPrefix + strings.TrimPrefix(digestOf(b), "sha256:") }

func desc(mediaType string, b []byte, extra map[string]any) map[string]any {
	d := map[string]any{"mediaType": mediaType, "digest": digestOf(b), "size": len(b)}
	for k, v := range extra {
		d[k] = v
	}
	return d
}

func mustJSON(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// layerTar returns an uncompressed layer with one file.
func layerTar(t testing.TB, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "hello.txt", Mode: 0o644, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// imageBlobs returns the layer, the config and the manifest of an image.
func imageBlobs(t testing.TB, content, arch string) (layer, config, manifest []byte) {
	t.Helper()
	layer = layerTar(t, content)
	config = mustJSON(t, map[string]any{
		"architecture": arch,
		"os":           "linux",
		"config":       map[string]any{"Cmd": []string{"/bin/sh"}},
		"rootfs":       map[string]any{"type": "layers", "diff_ids": []string{digestOf(layer)}},
	})
	manifest = mustJSON(t, map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        desc("application/vnd.oci.image.config.v1+json", config, nil),
		"layers":        []any{desc("application/vnd.oci.image.layer.v1.tar", layer, nil)},
	})
	return layer, config, manifest
}

// newLayout returns a layout with one image and the tag "1".
func newLayout(t testing.TB) testLayout {
	t.Helper()
	layer, config, manifest := imageBlobs(t, "hello\n", "amd64")
	index := mustJSON(t, map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests": []any{desc("application/vnd.oci.image.manifest.v1+json", manifest,
			map[string]any{"annotations": map[string]string{annotationRefName: "example.test/app:1"}})},
	})
	return testLayout{
		files: []file{
			{LayoutFile, []byte(`{"imageLayoutVersion":"1.0.0"}`)},
			{IndexFile, index},
			{blobName(layer), layer},
			{blobName(config), config},
			{blobName(manifest), manifest},
		},
		digest: digestOf(manifest),
	}
}

// replace returns a copy of l with the file name set to data.
func (l testLayout) replace(name string, data []byte) testLayout {
	out := testLayout{digest: l.digest}
	for _, f := range l.files {
		if f.name == name {
			f.data = data
		}
		out.files = append(out.files, f)
	}
	return out
}

// tarOf writes the layout as a tar stream, with folder entries and "./".
func tarOf(t testing.TB, l testLayout) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, d := range []string{"./", "./blobs/", "./blobs/sha256/"} {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range l.files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "./" + f.name, Mode: 0o644, Size: int64(len(f.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// stage adds the files of l to a new Stager and calls Finish.
func stage(t *testing.T, l testLayout, o Options) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	s, err := NewStager(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range l.files {
		if err := s.Add(f.name, int64(len(f.data)), bytes.NewReader(f.data)); err != nil {
			s.Close()
			return dir, "", err
		}
	}
	d, err := s.Finish()
	return dir, d, err
}

func TestStageTar(t *testing.T) {
	l := newLayout(t)
	dir := t.TempDir()
	got, err := StageTar(context.Background(), dir, bytes.NewReader(tarOf(t, l)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got != l.digest {
		t.Fatalf("digest = %s, want %s", got, l.digest)
	}
	// go-containerregistry reads the staged layout, as the store does.
	lp, err := layout.FromPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	ii, err := lp.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}
	im, err := ii.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	img, err := ii.Image(im.Manifests[0].Digest)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := img.Layers()
	if err != nil || len(layers) != 1 {
		t.Fatalf("layers = %d, %v", len(layers), err)
	}
	for _, f := range l.files {
		p := filepath.Join(dir, filepath.FromSlash(f.name))
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.Mode().IsRegular() {
			t.Errorf("%s: mode %v", f.name, fi.Mode())
		}
		hosttest.CheckMode(t, p, 0o600)
	}
}

func TestStagerAnyOrder(t *testing.T) {
	l := newLayout(t)
	slices.Reverse(l.files)
	_, d, err := stage(t, l, Options{})
	if err != nil || d != l.digest {
		t.Fatalf("Finish = %s, %v", d, err)
	}
}

func TestCheckName(t *testing.T) {
	hex64 := strings.Repeat("ab", 32)
	good := []string{LayoutFile, IndexFile, BlobPrefix + hex64}
	for _, n := range good {
		if err := CheckName(n); err != nil {
			t.Errorf("CheckName(%q) = %v", n, err)
		}
	}
	bad := []string{
		"", ".", "..", "/", "../index.json", "/etc/passwd", "./index.json", "index.json/",
		"manifest.json", "repositories", "blobs", "blobs/sha256", "blobs/sha256/",
		BlobPrefix + strings.ToUpper(hex64), BlobPrefix + hex64[:63], BlobPrefix + hex64 + "0",
		"blobs/sha512/" + hex64, BlobPrefix + "../../" + hex64[:58], "blobs//sha256/" + hex64,
		BlobPrefix + hex64 + "/x", "oci-layout\x00", "OCI-LAYOUT",
	}
	for _, n := range bad {
		if err := CheckName(n); !errors.Is(err, ErrInvalid) {
			t.Errorf("CheckName(%q) = %v, want ErrInvalid", n, err)
		}
	}
}

func TestStagerRefusesDigestAndShortData(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStager(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	data := []byte("blob data")
	wrong := BlobPrefix + strings.Repeat("0", 64)
	if err := s.Add(wrong, int64(len(data)), bytes.NewReader(data)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Add with a wrong digest = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(wrong))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the blob with the wrong digest stays: %v", err)
	}
	if err := s.Add(blobName(data), 100, bytes.NewReader(data)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Add with short data = %v", err)
	}
	if err := s.Add(blobName(data), -1, bytes.NewReader(data)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Add with a negative size = %v", err)
	}
	// Extra data after size bytes is not read.
	if err := s.Add(blobName(data), int64(len(data)), io.MultiReader(bytes.NewReader(data), strings.NewReader("more"))); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(blobName(data), int64(len(data)), bytes.NewReader(data)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Add of the same file two times = %v", err)
	}
	readErr := errors.New("read failed")
	if err := s.Add(IndexFile, 10, io.MultiReader(strings.NewReader("{"), errReader{readErr})); !errors.Is(err, readErr) {
		t.Fatalf("Add with a read error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, IndexFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file with the read error stays: %v", err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestStagerLimits(t *testing.T) {
	l := newLayout(t)
	if _, _, err := stage(t, l, Options{MaxFiles: 4}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxFiles 4: %v", err)
	}
	if _, _, err := stage(t, l, Options{MaxBytes: 100}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxBytes 100: %v", err)
	}
	dir := t.TempDir()
	s, err := NewStager(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The limit applies before Add reads the data.
	if err := s.Add(IndexFile, MaxIndex+1, errReader{errors.New("not read")}); !errors.Is(err, ErrLimit) {
		t.Errorf("index.json of MaxIndex+1 bytes: %v", err)
	}
	if err := s.Add(LayoutFile, MaxLayoutFile+1, errReader{errors.New("not read")}); !errors.Is(err, ErrLimit) {
		t.Errorf("oci-layout of MaxLayoutFile+1 bytes: %v", err)
	}
	if err := s.Add(BlobPrefix+strings.Repeat("0", 64), DefaultMaxBytes+1, errReader{errors.New("not read")}); !errors.Is(err, ErrLimit) {
		t.Errorf("blob of DefaultMaxBytes+1 bytes: %v", err)
	}
}

func TestNewStagerNeedsEmptyFolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStager(dir, Options{}); err == nil {
		t.Fatal("NewStager accepts a folder that is not empty")
	}
	if _, err := NewStager(filepath.Join(dir, "missing"), Options{}); err == nil {
		t.Fatal("NewStager accepts a missing folder")
	}
}

func TestStagerClosed(t *testing.T) {
	l := newLayout(t)
	dir := t.TempDir()
	s, err := NewStager(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range l.files {
		if err := s.Add(f.name, int64(len(f.data)), bytes.NewReader(f.data)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Finish(); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(IndexFile, 1, strings.NewReader("x")); err == nil {
		t.Fatal("Add after Finish works")
	}
	if _, err := s.Finish(); err == nil {
		t.Fatal("Finish two times works")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFinishChecks(t *testing.T) {
	l := newLayout(t)
	layer, config, manifest := imageBlobs(t, "hello\n", "amd64")
	manifestDesc := desc("application/vnd.oci.image.manifest.v1+json", manifest, nil)
	index := func(ds ...any) []byte {
		return mustJSON(t, map[string]any{"schemaVersion": 2, "manifests": ds})
	}
	badSize := desc("application/vnd.oci.image.manifest.v1+json", manifest, nil)
	badSize["size"] = len(manifest) + 1
	missingLayer := mustJSON(t, map[string]any{
		"schemaVersion": 2,
		"config":        desc("application/vnd.oci.image.config.v1+json", config, nil),
		"layers":        []any{desc("application/vnd.oci.image.layer.v1.tar", []byte("other"), nil)},
	})
	cases := []struct {
		name string
		l    testLayout
		tag  string
	}{
		{"no oci-layout", testLayout{files: l.files[1:]}, ""},
		{"no index", testLayout{files: append([]file{l.files[0]}, l.files[2:]...)}, ""},
		{"layout version", l.replace(LayoutFile, []byte(`{"imageLayoutVersion":"2.0.0"}`)), ""},
		{"layout not JSON", l.replace(LayoutFile, []byte(`{`)), ""},
		{"index not JSON", l.replace(IndexFile, []byte(`[1,2`)), ""},
		{"index data after JSON", l.replace(IndexFile, append(index(manifestDesc), " {}"...)), ""},
		{"index schema 1", l.replace(IndexFile, []byte(`{"schemaVersion":1,"manifests":[]}`)), ""},
		{"index empty", l.replace(IndexFile, index()), ""},
		{"bad descriptor size", l.replace(IndexFile, index(badSize)), ""},
		{"missing manifest blob", l.replace(IndexFile, index(desc("application/vnd.oci.image.manifest.v1+json", []byte("x"), nil))), ""},
		{"media type", l.replace(IndexFile, index(desc("application/json", manifest, nil))), ""},
		{"no media type", l.replace(IndexFile, index(desc("", manifest, nil))), ""},
		{"index type for a manifest", l.replace(IndexFile, index(desc("application/vnd.oci.image.index.v1+json", manifest, nil))), ""},
		{"Docker type for an OCI manifest", l.replace(IndexFile, index(desc("application/vnd.docker.distribution.manifest.v2+json", manifest, nil))), ""},
		{"bad digest", l.replace(IndexFile, []byte(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:ABC","size":1}]}`)), ""},
		{"md5 digest", l.replace(IndexFile, []byte(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"md5:abc","size":1}]}`)), ""},
		{"two images no tag", l.replace(IndexFile, index(manifestDesc, manifestDesc)), ""},
		{"unknown tag", l, "2"},
		{"missing layer", testLayout{files: append(l.replace(IndexFile, index(desc("application/vnd.oci.image.manifest.v1+json", missingLayer, nil))).files, file{blobName(missingLayer), missingLayer})}, ""},
		{"manifest not JSON", testLayout{files: append(l.replace(IndexFile, index(desc("application/vnd.oci.image.manifest.v1+json", []byte("{"), nil))).files, file{blobName([]byte("{")), []byte("{")})}, ""},
	}
	_ = layer
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, d, err := stage(t, c.l, Options{Tag: c.tag})
			t.Log(err)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("Finish = %q, %v; want ErrInvalid", d, err)
			}
		})
	}
}

func TestFinishTagAndNestedIndex(t *testing.T) {
	l := newLayout(t)
	_, d, err := stage(t, l, Options{Tag: "1"})
	if err != nil || d != l.digest {
		t.Fatalf("tag 1: %s, %v", d, err)
	}
	_, d, err = stage(t, l, Options{Tag: "example.test/app:1"})
	if err != nil || d != l.digest {
		t.Fatalf("full tag: %s, %v", d, err)
	}

	// A multi-platform image: index.json -> image index -> two images.
	l1, c1, m1 := imageBlobs(t, "amd64\n", "amd64")
	l2, c2, _ := imageBlobs(t, "arm64\n", "arm64")
	m2 := mustJSON(t, map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.docker.distribution.manifest.v2+json",
		"config":        desc("application/vnd.docker.container.image.v1+json", c2, nil),
		"layers":        []any{desc("application/vnd.docker.image.rootfs.diff.tar", l2, nil)},
	})
	inner := mustJSON(t, map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests": []any{
			desc("application/vnd.oci.image.manifest.v1+json", m1, map[string]any{"platform": map[string]string{"os": "linux", "architecture": "amd64"}}),
			desc("application/vnd.docker.distribution.manifest.v2+json", m2, map[string]any{"platform": map[string]string{"os": "linux", "architecture": "arm64"}}),
		},
	})
	outer := mustJSON(t, map[string]any{
		"schemaVersion": 2,
		"manifests":     []any{desc("application/vnd.oci.image.index.v1+json", inner, nil)},
	})
	unused := []byte("not referenced")
	ml := testLayout{files: []file{
		{LayoutFile, []byte(`{"imageLayoutVersion":"1.0.0"}`)}, {IndexFile, outer},
		{blobName(inner), inner}, {blobName(m1), m1}, {blobName(m2), m2},
		{blobName(c1), c1}, {blobName(c2), c2}, {blobName(l1), l1}, {blobName(l2), l2},
		{blobName(unused), unused},
	}}
	dir, d, err := stage(t, ml, Options{})
	if err != nil || d != digestOf(inner) {
		t.Fatalf("nested index: %s, %v; want %s", d, err, digestOf(inner))
	}
	if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(blobName(unused)))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Finish keeps the unused blob: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(blobName(l2)))); err != nil {
		t.Fatalf("Finish removes a used blob: %v", err)
	}
}

// chain returns a layout where index.json refers to n nested image
// indexes, and the last index refers to an image.
func chain(t *testing.T, n int) testLayout {
	t.Helper()
	l, c, m := imageBlobs(t, "x", "amd64")
	files := []file{{LayoutFile, []byte(`{"imageLayoutVersion":"1.0.0"}`)}, {blobName(m), m}, {blobName(l), l}, {blobName(c), c}}
	child := desc("application/vnd.oci.image.manifest.v1+json", m, nil)
	for i := 0; i < n; i++ {
		idx := mustJSON(t, map[string]any{"schemaVersion": 2, "manifests": []any{child}, "annotations": map[string]string{"n": fmt.Sprint(i)}})
		files = append(files, file{blobName(idx), idx})
		child = desc("application/vnd.oci.image.index.v1+json", idx, nil)
	}
	files = append(files, file{IndexFile, mustJSON(t, map[string]any{"schemaVersion": 2, "manifests": []any{child}})})
	return testLayout{files: files}
}

func TestFinishDepthLimit(t *testing.T) {
	if _, _, err := stage(t, chain(t, MaxDepth), Options{}); err != nil {
		t.Fatalf("%d nested indexes: %v", MaxDepth, err)
	}
	if _, _, err := stage(t, chain(t, MaxDepth+1), Options{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%d nested indexes: %v", MaxDepth+1, err)
	}
}

func TestStageTarRefuses(t *testing.T) {
	l := newLayout(t)
	type entry struct {
		hdr  tar.Header
		data string
	}
	cases := []struct {
		name    string
		entries []entry
	}{
		{"symlink folder", []entry{{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: "blobs", Linkname: "/etc"}}}},
		{"symlink file", []entry{{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: "index.json", Linkname: "../../etc/passwd"}}}},
		{"hard link", []entry{{hdr: tar.Header{Typeflag: tar.TypeLink, Name: "index.json", Linkname: "/etc/passwd"}}}},
		{"device", []entry{{hdr: tar.Header{Typeflag: tar.TypeChar, Name: "oci-layout", Devmajor: 1, Devminor: 3}}}},
		{"dot dot", []entry{{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "../index.json", Size: 2}, data: "{}"}}},
		{"absolute", []entry{{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "/tmp/index.json", Size: 2}, data: "{}"}}},
		{"other file", []entry{{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "manifest.json", Size: 2}, data: "[]"}}},
		{"other folder", []entry{{hdr: tar.Header{Typeflag: tar.TypeDir, Name: "blobs/sha512/"}}}},
		{"blob in folder", []entry{{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "blobs/sha256/x/y", Size: 1}, data: "x"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "stage")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			for _, e := range c.entries {
				h := e.hdr
				if err := tw.WriteHeader(&h); err != nil {
					t.Fatal(err)
				}
				if _, err := tw.Write([]byte(e.data)); err != nil {
					t.Fatal(err)
				}
			}
			// The valid files come after the bad entry.
			for _, f := range l.files {
				_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.name, Size: int64(len(f.data)), Mode: 0o644})
				_, _ = tw.Write(f.data)
			}
			_ = tw.Close()
			_, err := StageTar(context.Background(), dir, &buf, Options{})
			t.Log(err)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("StageTar = %v, want ErrInvalid", err)
			}
			names, _ := os.ReadDir(parent)
			if len(names) != 1 || names[0].Name() != "stage" {
				t.Fatalf("StageTar wrote outside the staging folder: %v", names)
			}
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				if e.Type()&os.ModeSymlink != 0 {
					t.Fatalf("StageTar made a link %s", e.Name())
				}
			}
		})
	}
}

func TestStageTarTruncatedAndCancelled(t *testing.T) {
	l := newLayout(t)
	data := tarOf(t, l)
	if _, err := StageTar(context.Background(), t.TempDir(), bytes.NewReader(data[:len(data)-1500]), Options{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("truncated: %v", err)
	}
	if _, err := StageTar(context.Background(), t.TempDir(), strings.NewReader("not a tar stream, but long enough to fill one block of five hundred and twelve bytes"+strings.Repeat("x", 600)), Options{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("not tar: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StageTar(ctx, t.TempDir(), bytes.NewReader(data), Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	// Many folder entries.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for range maxSkipped + 1 {
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "blobs/"})
	}
	_ = tw.Close()
	if _, err := StageTar(context.Background(), t.TempDir(), &buf, Options{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("many folders: %v", err)
	}
}

func TestQuote(t *testing.T) {
	got := quote("a\x1b[31m\u202e" + strings.Repeat("x", 300))
	if strings.ContainsAny(got, "\x1b\u202e") || len(got) > maxShown+8 {
		t.Fatalf("quote = %q", got)
	}
}
