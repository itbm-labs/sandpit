package move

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
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
)

// testManifest returns a valid manifest with the disk forms formats.
func testManifest(formats ...string) *Manifest {
	confirm := false
	m := &Manifest{
		Format: Format,
		Source: Source{DaemonID: "d1", Version: "0.4.0", OS: "linux", Arch: "amd64", Backend: "gvisor"},
		Sandbox: Sandbox{
			Name:      "claude-app",
			Agent:     "claude",
			Mode:      "mountless",
			Workdir:   "/home/agent/workspace",
			Template:  TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/claude:1", Digest: "sha256:" + strings.Repeat("a", 64)},
			Resources: Resources{CPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 8 << 30},
			Labels:    map[string]string{"team": "core"},
			Env:       map[string]string{"FOO": "bar"},
			AgentArgs: []string{"--verbose"},
			SSHAgent:  &SSHAgent{Enabled: true, Keys: []string{"SHA256:abc"}, Confirm: &confirm},
			Ports:     []Port{{HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}},
			Mounts:    []Mount{{Source: "/data", Destination: "/data", ReadOnly: true}},
			Shadows:   []string{"node_modules", ".env"},

			ShadowFiles: []string{".env"},

			CreatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		},
		Services:       []string{"anthropic", "github"},
		CustomSecrets:  []string{"NPM_TOKEN"},
		SandboxSecrets: []string{"DB_PASSWORD"},
		Rules: []Rule{{ID: "r1", Decision: "allow", Kind: "http", Hosts: []string{"example.com"},
			Methods: []string{"GET"}, Paths: []string{"/api/*"}, Sandbox: "claude-app", Source: "user"}},
		Disk:          Disk{Formats: formats, LayerBytes: 1 << 20},
		ReviewChanges: 0,
	}
	for _, f := range formats {
		if f == DiskFormatImage {
			m.Disk.ImageBytes = 1 << 20
		}
	}
	return m
}

// tmplFile is a file of a test template layout.
type tmplFile struct {
	name string
	data []byte
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// testTemplate returns the files of an OCI layout with one image, the
// digest of the image manifest, and the bytes of the blobs.
func testTemplate(t testing.TB) ([]tmplFile, string, int64) {
	t.Helper()
	layer := []byte("layer data")
	config := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":["sha256:` + sha(layer) + `"]}}`)
	d := func(mt string, b []byte) map[string]any {
		return map[string]any{"mediaType": mt, "digest": "sha256:" + sha(b), "size": len(b)}
	}
	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        d("application/vnd.oci.image.config.v1+json", config),
		"layers":        []any{d("application/vnd.oci.image.layer.v1.tar", layer)},
	})
	if err != nil {
		t.Fatal(err)
	}
	index, err := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": []any{d("application/vnd.oci.image.manifest.v1+json", manifest)}})
	if err != nil {
		t.Fatal(err)
	}
	files := []tmplFile{
		{layoutstage.LayoutFile, []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{layoutstage.IndexFile, index},
		{layoutstage.BlobPrefix + sha(manifest), manifest},
		{layoutstage.BlobPrefix + sha(config), config},
		{layoutstage.BlobPrefix + sha(layer), layer},
	}
	return files, "sha256:" + sha(manifest), int64(len(manifest) + len(config) + len(layer))
}

// layerEntryT is a test layer entry.
type layerEntryT struct {
	hdr  tar.Header
	data string
}

// testLayer returns layer entries with all kinds of headers.
func testLayer() []layerEntryT {
	long := strings.Repeat("d", 120) + "/" + strings.Repeat("f", 150)
	mt := time.Date(2026, 11, 30, 8, 0, 0, 123456789, time.UTC)
	return []layerEntryT{
		{hdr: tar.Header{Typeflag: tar.TypeDir, Name: "home/agent/", Mode: 0o755, Uid: 1000, Gid: 1000, ModTime: mt}},
		{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "home/agent/a.txt", Mode: 0o644, Uid: 1000, Gid: 1000, ModTime: mt,
			PAXRecords: map[string]string{"SCHILY.xattr.user.test": "value"}}, data: "hello"},
		{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: "home/agent/link", Linkname: "/etc/hostname", Mode: 0o777, ModTime: mt}},
		{hdr: tar.Header{Typeflag: tar.TypeLink, Name: "home/agent/hard", Linkname: "home/agent/a.txt", Mode: 0o644, ModTime: mt}},
		{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "home/agent/.wh.old", Mode: 0o600, ModTime: mt}},
		{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "opt/.wh..wh..opq", Mode: 0o600, ModTime: mt}},
		{hdr: tar.Header{Typeflag: tar.TypeFifo, Name: "run/fifo", Mode: 0o600, ModTime: mt}},
		{hdr: tar.Header{Typeflag: tar.TypeReg, Name: long, Mode: 0o600, Uid: 3_000_000, Gid: 3_000_000, ModTime: mt}, data: strings.Repeat("x", 5000)},
	}
}

// writeBundle writes a bundle with the manifest m, the template files and
// the layer entries.
func writeBundle(t testing.TB, m *Manifest, tmpl []tmplFile, layer []layerEntryT) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Manifest(m); err != nil {
		t.Fatal(err)
	}
	for _, f := range tmpl {
		if err := w.TemplateFile(f.name, int64(len(f.data)), bytes.NewReader(f.data)); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range layer {
		h := e.hdr
		h.Size = int64(len(e.data))
		if err := w.RootfsEntry(&h, strings.NewReader(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRoundTripLayer(t *testing.T) {
	tmpl, digest, blobBytes := testTemplate(t)
	m := testManifest(DiskFormatLayer, DiskFormatImage)
	m.Sandbox.Template.Digest = digest
	m.TemplateBytes = blobBytes
	layer := testLayer()
	data := writeBundle(t, m, tmpl, layer)

	stageDir := t.TempDir()
	st, err := layoutstage.NewStager(stageDir, layoutstage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var out bytes.Buffer
	tw := tar.NewWriter(&out)

	r := NewReader(bytes.NewReader(data), Limits{})
	p, err := r.Next()
	if err != nil || p.Kind != PartManifest {
		t.Fatalf("first part = %v, %v", p.Kind, err)
	}
	want, _ := EncodeManifest(m)
	got, _ := EncodeManifest(p.Manifest)
	if !bytes.Equal(want, got) {
		t.Fatalf("manifest = %s, want %s", got, want)
	}
	var tmplSeen, layerSeen int
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch p.Kind {
		case PartTemplate:
			if err := st.Add(p.Name, p.Size, p.Data); err != nil {
				t.Fatal(err)
			}
			tmplSeen++
		case PartRootfs:
			e := layer[layerSeen]
			h := p.Header
			if h.Name != e.hdr.Name || h.Linkname != e.hdr.Linkname || h.Typeflag != e.hdr.Typeflag ||
				h.Mode != e.hdr.Mode || h.Uid != e.hdr.Uid || h.Gid != e.hdr.Gid || !h.ModTime.Equal(e.hdr.ModTime) {
				t.Errorf("entry %d: header %+v, want %+v", layerSeen, h, e.hdr)
			}
			if p.Name != e.hdr.Name {
				t.Errorf("entry %d: name %q", layerSeen, p.Name)
			}
			for k, v := range e.hdr.PAXRecords {
				if h.PAXRecords[k] != v {
					t.Errorf("entry %d: PAX record %s = %q", layerSeen, k, h.PAXRecords[k])
				}
			}
			if _, ok := h.PAXRecords["path"]; ok {
				t.Errorf("entry %d keeps the PAX record path", layerSeen)
			}
			b, err := io.ReadAll(p.Data)
			if err != nil || string(b) != e.data {
				t.Errorf("entry %d: data %q, %v", layerSeen, b, err)
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(b); err != nil {
				t.Fatal(err)
			}
			layerSeen++
		default:
			t.Fatalf("part kind %v", p.Kind)
		}
	}
	if tmplSeen != len(tmpl) || layerSeen != len(layer) {
		t.Fatalf("parts: %d template files, %d layer entries", tmplSeen, layerSeen)
	}
	end := r.End()
	if end == nil || end.Entries != int64(len(tmpl)+len(layer)) || end.TemplateBytes != blobBytes || end.LayerBytes != 5005 || end.DiskBytes != 0 {
		t.Fatalf("end = %+v", end)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("Next after the end = %v", err)
	}

	// The template is a valid layout with the digest of the manifest.
	d, err := st.Finish()
	if err != nil || d != digest {
		t.Fatalf("Finish = %s, %v; want %s", d, err, digest)
	}

	// The layer that the importer writes again passes savelayer.Filter.
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := savelayer.Filter(context.Background(), &out, io.Discard, savelayer.Options{})
	if err != nil {
		t.Fatalf("savelayer.Filter: %v (%+v)", err, res)
	}
}

func TestRoundTripDisk(t *testing.T) {
	dir := t.TempDir()
	const size = 4 << 20
	src, err := CreateSparse(filepath.Join(dir, "src.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	writes := map[int64]string{0: "boot", 5000: "inside a block", 1<<20 + 4095: "across a boundary", size - 3: "end"}
	for off, s := range writes {
		if _, err := src.WriteAt([]byte(s), off); err != nil {
			t.Fatal(err)
		}
	}
	// A block of zeros that is allocated.
	if _, err := src.WriteAt(make([]byte, 8192), 2<<20); err != nil {
		t.Fatal(err)
	}
	m := testManifest(DiskFormatImage)
	m.Disk.ImageBytes = size
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Manifest(m); err != nil {
		t.Fatal(err)
	}
	if err := w.DiskFile(src); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if buf.Len() > size/2 {
		t.Errorf("the bundle has %d bytes for a sparse image of %d bytes", buf.Len(), size)
	}

	r := NewReader(&buf, Limits{})
	p, err := r.Next()
	if err != nil || p.Kind != PartManifest {
		t.Fatalf("first part: %v, %v", p.Kind, err)
	}
	dst, err := CreateSparse(filepath.Join(dir, "dst.img"), p.Manifest.Disk.ImageBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	var last int64 = -1
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if p.Kind != PartDisk || p.Offset <= last {
			t.Fatalf("part %v at %d", p.Kind, p.Offset)
		}
		last = p.Offset
		if err := WriteSparse(dst, p.Offset, p.Data, p.Size); err != nil {
			t.Fatal(err)
		}
	}
	a, err := os.ReadFile(filepath.Join(dir, "src.img"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "dst.img"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("the imported disk image is not the same as the source")
	}
	if r.End().DiskBytes == 0 || r.End().DiskBytes >= size {
		t.Fatalf("end = %+v", r.End())
	}
}

func TestRoundTripEmptyParts(t *testing.T) {
	// A bundle with only the manifest: no template, an empty layer.
	data := writeBundle(t, testManifest(DiskFormatLayer), nil, nil)
	r := NewReader(bytes.NewReader(data), Limits{})
	if p, err := r.Next(); err != nil || p.Kind != PartManifest {
		t.Fatal(p.Kind, err)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if *r.End() != (End{}) {
		t.Fatalf("end = %+v", r.End())
	}
}

func TestWriterSkipsTopFolder(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Manifest(testManifest(DiskFormatLayer)); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{".", "./"} {
		if err := w.RootfsEntry(&tar.Header{Typeflag: tar.TypeDir, Name: n}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := NewReader(&buf, Limits{})
	r.Next()
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestWriterRefuses(t *testing.T) {
	tmpl, _, blobBytes := testTemplate(t)
	cases := []struct {
		name string
		run  func(w *Writer) error
	}{
		{"no manifest", func(w *Writer) error { return w.TemplateFile(tmpl[0].name, 1, strings.NewReader("x")) }},
		{"close with no manifest", func(w *Writer) error { return w.Close() }},
		{"bad manifest", func(w *Writer) error { m := testManifest(DiskFormatLayer); m.Format = "x"; return w.Manifest(m) }},
		{"two manifests", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			return w.Manifest(testManifest(DiskFormatLayer))
		}},
		{"template name", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			return w.TemplateFile("../etc/passwd", 1, strings.NewReader("x"))
		}},
		{"template twice", func(w *Writer) error {
			m := testManifest(DiskFormatLayer)
			m.TemplateBytes = blobBytes
			w.Manifest(m)
			w.TemplateFile(tmpl[0].name, int64(len(tmpl[0].data)), bytes.NewReader(tmpl[0].data))
			return w.TemplateFile(tmpl[0].name, int64(len(tmpl[0].data)), bytes.NewReader(tmpl[0].data))
		}},
		{"template over manifest", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			return w.TemplateFile(tmpl[2].name, int64(len(tmpl[2].data)), bytes.NewReader(tmpl[2].data))
		}},
		{"template short data", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			return w.TemplateFile(tmpl[0].name, 100, strings.NewReader("x"))
		}},
		{"template after layer", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			w.RootfsEntry(&tar.Header{Typeflag: tar.TypeDir, Name: "a/"}, nil)
			return w.TemplateFile(tmpl[0].name, int64(len(tmpl[0].data)), bytes.NewReader(tmpl[0].data))
		}},
		{"too many template files", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			for i := 0; ; i++ {
				name := fmt.Sprintf("%s%064x", layoutstage.BlobPrefix, i)
				if err := w.TemplateFile(name, 0, strings.NewReader("")); err != nil {
					if i != layoutstage.DefaultMaxFiles || !errors.Is(err, ErrLimit) {
						return fmt.Errorf("file %d: %w", i, err)
					}
					return err
				}
			}
		}},
		{"template over the largest size", func(w *Writer) error {
			m := testManifest(DiskFormatLayer)
			m.TemplateBytes = layoutstage.DefaultMaxBytes + 1
			w.Manifest(m)
			err := w.TemplateFile(tmpl[2].name, layoutstage.DefaultMaxBytes+1, strings.NewReader(""))
			if !errors.Is(err, ErrLimit) {
				return fmt.Errorf("not ErrLimit: %w", err)
			}
			return err
		}},
		{"layer over the largest size", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			err := w.RootfsEntry(&tar.Header{Typeflag: tar.TypeReg, Name: "big", Size: savelayer.DefaultMaxBytes + 1}, strings.NewReader(""))
			if !errors.Is(err, ErrLimit) {
				return fmt.Errorf("not ErrLimit: %w", err)
			}
			return err
		}},
		{"layer without form", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatImage))
			return w.RootfsEntry(&tar.Header{Typeflag: tar.TypeDir, Name: "a/"}, nil)
		}},
		{"layer dot dot", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			return w.RootfsEntry(&tar.Header{Typeflag: tar.TypeReg, Name: "../x"}, strings.NewReader(""))
		}},
		{"layer device with data", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			return w.RootfsEntry(&tar.Header{Typeflag: tar.TypeChar, Name: "dev/x", Size: 3}, strings.NewReader("abc"))
		}},
		{"disk without form", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer))
			return w.DiskExtent(0, 4096, bytes.NewReader(make([]byte, 4096)))
		}},
		{"both forms", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatLayer, DiskFormatImage))
			w.RootfsEntry(&tar.Header{Typeflag: tar.TypeDir, Name: "a/"}, nil)
			return w.DiskExtent(0, 4096, bytes.NewReader(make([]byte, 4096)))
		}},
		{"extent not aligned", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatImage))
			return w.DiskExtent(100, 4096, bytes.NewReader(make([]byte, 4096)))
		}},
		{"extent overlaps", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatImage))
			w.DiskExtent(0, 8192, bytes.NewReader(make([]byte, 8192)))
			return w.DiskExtent(4096, 4096, bytes.NewReader(make([]byte, 4096)))
		}},
		{"extent after image", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatImage))
			return w.DiskExtent(1<<20, 4096, bytes.NewReader(make([]byte, 4096)))
		}},
		{"disk file without form", func(w *Writer) error {
			m := testManifest(DiskFormatLayer)
			m.Disk.ImageBytes = 0
			w.Manifest(m)
			f, err := os.CreateTemp(t.TempDir(), "img")
			if err != nil {
				return err
			}
			defer f.Close()
			return w.DiskFile(f)
		}},
		{"disk file size", func(w *Writer) error {
			w.Manifest(testManifest(DiskFormatImage))
			f, err := os.CreateTemp(t.TempDir(), "img")
			if err != nil {
				return err
			}
			defer f.Close()
			return w.DiskFile(f)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := NewWriter(io.Discard)
			err := c.run(w)
			if err == nil {
				t.Fatal("no error")
			}
			if err2 := w.Close(); err2 == nil && !strings.Contains(c.name, "close") {
				t.Fatalf("Close after the error %v works", err)
			}
		})
	}
}

func TestErrorsDoNotQuoteLayerNames(t *testing.T) {
	m := testManifest(DiskFormatLayer)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	mdata, _ := EncodeManifest(m)
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: ManifestName, Size: int64(len(mdata))})
	tw.Write(mdata)
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: RootfsPrefix + "ok/../TOPSECRET"})
	tw.Close()
	r := NewReader(&buf, Limits{})
	r.Next()
	_, err := r.Next()
	if !errors.Is(err, ErrFormat) || strings.Contains(err.Error(), "TOPSECRET") {
		t.Fatalf("error = %v", err)
	}
	w := NewWriter(io.Discard)
	w.Manifest(m)
	err = w.RootfsEntry(&tar.Header{Typeflag: tar.TypeReg, Name: "/TOPSECRET"}, strings.NewReader(""))
	if err == nil || strings.Contains(err.Error(), "TOPSECRET") {
		t.Fatalf("writer error = %v", err)
	}
}
