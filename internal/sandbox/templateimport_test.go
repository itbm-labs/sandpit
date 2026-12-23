package sandbox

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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
)

// newImportEnv returns a test manager with a lot of free disk space.
func newImportEnv(t *testing.T, opts ...envOpt) *testEnv {
	t.Helper()
	te := newTestEnv(t, opts...)
	te.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	return te
}

// importImage is the test image of the imports.
func importImage(t testing.TB) v1.Image {
	t.Helper()
	return testImage(t, map[string]string{templates.LabelAgentName: "shell"}, "/home/agent")
}

// archiveOf returns a Docker archive of img with the tag ref, or with no
// tag when ref is "".
func archiveOf(t testing.TB, img v1.Image, ref string) []byte {
	t.Helper()
	var r name.Reference
	var err error
	if ref == "" {
		d, derr := img.Digest()
		if derr != nil {
			t.Fatal(derr)
		}
		// A digest reference gives no RepoTags.
		r, err = name.NewDigest("example.com/untagged@" + d.String())
	} else {
		r, err = name.NewTag(ref)
	}
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := tarball.Write(r, img, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// layoutOf returns an OCI layout with img and the annotations ann, as a
// tar stream.
func layoutOf(t testing.TB, img v1.Image, ann map[string]string) []byte {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "layout")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(ann)); err != nil {
		t.Fatal(err)
	}
	return tarDir(t, dir)
}

// tarDir returns a tar stream of the files in dir.
func tarDir(t testing.TB, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel) + "/", Typeflag: tar.TypeDir, Mode: 0o755})
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tarEntry is an entry of a test tar stream.
type tarEntry struct {
	name string
	typ  byte
	body string
	link string
}

// tarOf returns a tar stream with the entries.
func tarOf(t testing.TB, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Linkname: e.link}
		if typ == tar.TypeXGlobalHeader {
			hdr = &tar.Header{Name: e.name, Typeflag: typ, PAXRecords: map[string]string{"comment": e.body}}
		}
		if typ == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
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

// manifestJSON returns a manifest.json with one image.
func manifestJSON(config string, tags []string, layers ...string) string {
	b, _ := json.Marshal([]archiveManifest{{Config: config, RepoTags: tags, Layers: layers}})
	return string(b)
}

// importDirEntries returns the names in the import folder.
func importDirEntries(t *testing.T, te *testEnv) []string {
	t.Helper()
	ents, err := os.ReadDir(te.paths.ImportDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// noStage fails the test when the import folder has a template staging
// folder.
func noStage(t *testing.T, te *testEnv) {
	t.Helper()
	for _, n := range importDirEntries(t, te) {
		if strings.HasPrefix(n, importStagePrefix) {
			t.Errorf("the import folder has the staging folder %s", n)
		}
	}
}

// importOK imports a stream and waits for the operation.
func importOK(t *testing.T, te *testEnv, data []byte, req TemplateImportRequest) *Operation {
	t.Helper()
	op, err := te.m.ImportTemplate(context.Background(), bytes.NewReader(data), req)
	if err != nil {
		t.Fatalf("import %+v: %v", req, err)
	}
	if op.Kind != OpTemplateImport {
		t.Errorf("operation kind %s", op.Kind)
	}
	end := te.mustOp(op, nil)
	if end.Template == nil {
		t.Fatal("the operation has no template")
	}
	noStage(t, te)
	return end
}

// TestImportTemplateFormats imports both formats, with the name of the
// stream and with a tag.
func TestImportTemplateFormats(t *testing.T) {
	te := newImportEnv(t)
	img := importImage(t)
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}

	// A Docker archive with the name in the stream. The store makes a
	// Docker manifest for the image, so the digest is not the digest of img.
	op := importOK(t, te, archiveOf(t, img, "registry.example/team/base:1"), TemplateImportRequest{Format: ImportDockerArchive})
	if op.Target != "registry.example/team/base:1" || op.Template.Config.Labels[templates.LabelAgentName] != "shell" {
		t.Errorf("operation %+v, template %+v", op, op.Template)
	}
	if !strings.Contains(strings.Join(op.Template.Refs, " "), "registry.example/team/base:1") {
		t.Errorf("refs %v", op.Template.Refs)
	}
	if _, err := te.tpl.Get("registry.example/team/base:1"); err != nil {
		t.Errorf("the store has no template: %v", err)
	}
	if op.Template.RootfsDir == "" {
		t.Error("the gVisor backend needs the root file system")
	}

	// A Docker archive with a tag in place of its RepoTags.
	op = importOK(t, te, archiveOf(t, img, "registry.example/team/base:1"), TemplateImportRequest{Format: ImportDockerArchive, Tag: " other:2 "})
	if op.Target != "docker.io/library/other:2" || len(op.Template.Refs) != 2 {
		t.Errorf("target %s, refs %v", op.Target, op.Template.Refs)
	}
	if _, err := te.tpl.Get("docker.io/library/other:2"); err != nil {
		t.Errorf("the store has no template: %v", err)
	}

	// An OCI layout with the containerd annotation.
	op = importOK(t, te, layoutOf(t, img, map[string]string{annotationImageName: "registry.example/layout:3"}),
		TemplateImportRequest{Format: ImportOCILayout})
	if op.Target != "registry.example/layout:3" || op.Template.Digest != digest.String() {
		t.Errorf("target %s, digest %s", op.Target, op.Template.Digest)
	}
	// An OCI layout with a reference in org.opencontainers.image.ref.name.
	op = importOK(t, te, layoutOf(t, img, map[string]string{annotationRefName: "ref-name:4"}),
		TemplateImportRequest{Format: ImportOCILayout})
	if op.Target != "docker.io/library/ref-name:4" {
		t.Errorf("target %s", op.Target)
	}
	// An OCI layout with only a tag in ref.name needs the tag of the request.
	op = importOK(t, te, layoutOf(t, img, map[string]string{annotationRefName: "latest"}),
		TemplateImportRequest{Format: ImportOCILayout, Tag: "registry.example/x/y:5"})
	if op.Target != "registry.example/x/y:5" {
		t.Errorf("target %s", op.Target)
	}
	// The image of the three layouts has the three references.
	tpl, err := te.tpl.Get("registry.example/x/y:5")
	if err != nil {
		t.Fatal(err)
	}
	if len(tpl.Refs) != 3 {
		t.Errorf("refs %v", tpl.Refs)
	}
	for _, l := range te.tpl.List() {
		for _, r := range l.Refs {
			if strings.Contains(r, "oci-layout") || strings.Contains(r, "docker-archive") || strings.Contains(r, importStagePrefix) {
				t.Errorf("the store records the staging path: %v", l.Refs)
			}
		}
	}
}

// TestImportTemplateLinks imports a Docker archive whose layer is a
// symbolic link, as docker save writes it.
func TestImportTemplateLinks(t *testing.T) {
	te := newImportEnv(t)
	img := importImage(t)
	cfg, err := img.RawConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	rc, err := layers[0].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	layer, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	data := tarOf(t,
		tarEntry{name: "blobs/", typ: tar.TypeDir},
		tarEntry{name: "blobs/config.json", body: string(cfg)},
		tarEntry{name: "blobs/layer.tar", body: string(layer)},
		tarEntry{name: "abc/", typ: tar.TypeDir},
		tarEntry{name: "abc/layer.tar", typ: tar.TypeSymlink, link: "../blobs/layer.tar"},
		tarEntry{name: "config.json", typ: tar.TypeLink, link: "blobs/config.json"},
		tarEntry{name: "manifest.json", body: manifestJSON("config.json", []string{"linked:1"}, "abc/layer.tar")},
	)
	op := importOK(t, te, data, TemplateImportRequest{Format: ImportDockerArchive})
	if op.Target != "docker.io/library/linked:1" || op.Template.Config.Labels[templates.LabelAgentName] != "shell" {
		t.Errorf("operation %+v, template %+v", op, op.Template)
	}
}

// TestImportTemplateRequest checks the request errors.
func TestImportTemplateRequest(t *testing.T) {
	te := newImportEnv(t)
	img := importImage(t)
	archive := archiveOf(t, img, "registry.example/base:1")
	for _, tc := range []struct {
		name string
		r    io.Reader
		req  TemplateImportRequest
		msg  string
	}{
		{"no reader", nil, TemplateImportRequest{Format: ImportDockerArchive}, "needs an image stream"},
		{"no format", bytes.NewReader(archive), TemplateImportRequest{}, "unknown template import format"},
		{"bad format", bytes.NewReader(archive), TemplateImportRequest{Format: "tar"}, "unknown template import format"},
		{"digest tag", bytes.NewReader(archive), TemplateImportRequest{Format: ImportDockerArchive,
			Tag: "x@sha256:" + strings.Repeat("a", 64)}, "it has a digest"},
		{"layout tag", bytes.NewReader(archive), TemplateImportRequest{Format: ImportDockerArchive, Tag: "oci-layout:/tmp/x"},
			"must be a registry reference"},
		{"archive tag", bytes.NewReader(archive), TemplateImportRequest{Format: ImportDockerArchive, Tag: "docker-archive:/x.tar"},
			"must be a registry reference"},
		{"bad tag", bytes.NewReader(archive), TemplateImportRequest{Format: ImportDockerArchive, Tag: "UPPER CASE"}, "bad template reference"},
		{"long tag", bytes.NewReader(archive), TemplateImportRequest{Format: ImportDockerArchive, Tag: strings.Repeat("a", 600)},
			"more than 512 bytes"},
		{"no name in archive", bytes.NewReader(archiveOf(t, img, "")), TemplateImportRequest{Format: ImportDockerArchive},
			"does not name the image"},
		{"no name in layout", bytes.NewReader(layoutOf(t, img, map[string]string{annotationRefName: "latest"})),
			TemplateImportRequest{Format: ImportOCILayout}, "does not name the image"},
		{"bad repo tag", bytes.NewReader(tarOf(t,
			tarEntry{name: "c.json", body: "{}"},
			tarEntry{name: "manifest.json", body: manifestJSON("c.json", []string{"Bad Tag"})})),
			TemplateImportRequest{Format: ImportDockerArchive}, "which is not valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := te.m.ImportTemplate(context.Background(), tc.r, tc.req)
			e := wantCode(t, err, CodeInvalid)
			if !strings.Contains(e.Message, tc.msg) {
				t.Errorf("message %q, want %q", e.Message, tc.msg)
			}
			noStage(t, te)
		})
	}

	// A closed manager.
	te.m.Close()
	_, err := te.m.ImportTemplate(context.Background(), bytes.NewReader(archive), TemplateImportRequest{Format: ImportDockerArchive})
	wantCode(t, err, CodeUnavailable)
	noStage(t, te)
}

// TestImportTemplateBadStreams checks streams that are not valid, in both
// formats. The staging folder goes away each time.
func TestImportTemplateBadStreams(t *testing.T) {
	te := newImportEnv(t)
	img := importImage(t)
	good := layoutOf(t, img, map[string]string{annotationImageName: "a:1"})
	multi := tarDir(t, te.layout)
	for _, tc := range []struct {
		name   string
		format string
		data   []byte
	}{
		{"archive not tar", ImportDockerArchive, []byte(strings.Repeat("not a tar stream ", 64))},
		{"archive empty", ImportDockerArchive, nil},
		{"archive is a layout", ImportDockerArchive, good},
		{"archive truncated", ImportDockerArchive, archiveOf(t, img, "a:1")[:2000]},
		{"layout not tar", ImportOCILayout, []byte(strings.Repeat("not a tar stream ", 64))},
		{"layout empty", ImportOCILayout, nil},
		{"layout is an archive", ImportOCILayout, archiveOf(t, img, "a:1")},
		{"layout truncated", ImportOCILayout, good[:len(good)/2]},
		{"layout with three images", ImportOCILayout, multi},
		{"layout with a bad index", ImportOCILayout, tarOf(t,
			tarEntry{name: "oci-layout", body: `{"imageLayoutVersion":"1.0.0"}`},
			tarEntry{name: "index.json", body: `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:` +
				strings.Repeat("0", 64) + `","size":2}]}`})},
		{"layout with an escape", ImportOCILayout, tarOf(t, tarEntry{name: "../escape", body: "x"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := te.m.ImportTemplate(context.Background(), bytes.NewReader(tc.data), TemplateImportRequest{Format: tc.format, Tag: "bad:1"})
			wantCode(t, err, CodeInvalid)
			noStage(t, te)
		})
	}
	if _, err := te.tpl.Get("bad:1"); !errors.Is(err, templates.ErrNotFound) {
		t.Errorf("the store has a template: %v", err)
	}
	if _, err := os.Stat(filepath.Join(te.paths.ImportDir(), "..", "escape")); err == nil {
		t.Error("the layout wrote outside the staging folder")
	}
}

// TestStageArchive checks the checks of a Docker archive.
func TestStageArchive(t *testing.T) {
	cfg := tarEntry{name: "c.json", body: "{}"}
	l := tarEntry{name: "l.tar", body: "layer"}
	mf := func(config string, tags []string, layers ...string) tarEntry {
		return tarEntry{name: "manifest.json", body: manifestJSON(config, tags, layers...)}
	}
	many := make([]string, maxImportLayers+1)
	for i := range many {
		many[i] = "l.tar"
	}
	tags := make([]string, maxArchiveTags+1)
	for i := range tags {
		tags[i] = fmt.Sprintf("t:%d", i)
	}
	for _, tc := range []struct {
		name string
		data []byte
		msg  string
	}{
		{"truncated header", tarOf(t, cfg, l, mf("c.json", nil, "l.tar"))[:1100], "ends in the middle"},
		{"truncated manifest", tarOf(t, tarEntry{name: "manifest.json", body: strings.Repeat(" ", 600) + manifestJSON("c.json", nil)})[:900],
			"ends in the middle"},
		{"no manifest", tarOf(t, cfg, l), "has no manifest.json"},
		{"manifest is a folder", tarOf(t, cfg, tarEntry{name: "manifest.json", typ: tar.TypeDir}), "has no manifest.json"},
		{"manifest is a global header", tarOf(t, cfg, tarEntry{name: "manifest.json", typ: tar.TypeXGlobalHeader, body: "g"},
			mf("c.json", nil)), "has no manifest.json"},
		{"config is a global header", tarOf(t, tarEntry{name: "c.json", typ: tar.TypeXGlobalHeader, body: "g"}, cfg, mf("c.json", nil)),
			"is not a regular file"},
		{"manifest not JSON", tarOf(t, cfg, tarEntry{name: "manifest.json", body: "{"}), "is not valid"},
		{"data after manifest", tarOf(t, cfg, tarEntry{name: "manifest.json", body: manifestJSON("c.json", nil) + " []"}), "is not valid"},
		{"no image", tarOf(t, cfg, tarEntry{name: "manifest.json", body: "[]"}), "has 0 images"},
		{"two images", tarOf(t, cfg, tarEntry{name: "manifest.json", body: `[{"Config":"c.json"},{"Config":"c.json"}]`}), "has 2 images"},
		{"empty config name", tarOf(t, cfg, mf("", nil)), "names a file that is not valid"},
		{"no config", tarOf(t, l, mf("c.json", nil, "l.tar")), "has no file"},
		{"no layer", tarOf(t, cfg, mf("c.json", nil, "l.tar")), "has no file"},
		{"layer outside", tarOf(t, cfg, l, mf("c.json", nil, "../l.tar")), "has no file"},
		{"config is a folder", tarOf(t, tarEntry{name: "c.json", typ: tar.TypeDir}, mf("c.json", nil)), "is not a regular file"},
		{"link to a link", tarOf(t, cfg, l, tarEntry{name: "a", typ: tar.TypeSymlink, link: "b"},
			tarEntry{name: "b", typ: tar.TypeSymlink, link: "l.tar"}, mf("c.json", nil, "a")), "does not point to a regular file"},
		{"link to a folder", tarOf(t, cfg, tarEntry{name: "d", typ: tar.TypeDir}, tarEntry{name: "a", typ: tar.TypeSymlink, link: "d"},
			mf("c.json", nil, "a")), "does not point to a regular file"},
		{"link to nothing", tarOf(t, cfg, tarEntry{name: "a", typ: tar.TypeLink, link: "gone"}, mf("c.json", nil, "a")), "has no file"},
		{"device", tarOf(t, cfg, tarEntry{name: "dev", typ: tar.TypeChar}), "is not a file, a folder or a link"},
		{"long name", tarOf(t, cfg, tarEntry{name: strings.Repeat("n", maxArchiveName+1), body: "x"}), "more than 1024 bytes"},
		{"long link", tarOf(t, cfg, tarEntry{name: "a", typ: tar.TypeSymlink, link: strings.Repeat("n", maxArchiveName+1)}), "more than 1024 bytes"},
		{"large manifest", tarOf(t, cfg, tarEntry{name: "manifest.json", body: strings.Repeat(" ", maxArchiveManifest+1)}), "more than 1048576 bytes"},
		{"large config", tarOf(t, tarEntry{name: "c.json", body: strings.Repeat(" ", maxImportConfig+1)}, mf("c.json", nil)), "more than 8388608 bytes"},
		{"many layers", tarOf(t, cfg, l, mf("c.json", nil, many...)), "the limit is 500"},
		{"many tags", tarOf(t, cfg, mf("c.json", tags)), "the limit is 16"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := stageArchive(t.TempDir(), bytes.NewReader(tc.data))
			var e *Error
			if !errors.As(err, &e) || e.Code != CodeInvalid {
				t.Fatalf("error %v, want CodeInvalid", err)
			}
			if !strings.Contains(e.Message, tc.msg) || e.Hint != archiveHint {
				t.Errorf("message %q, hint %q, want %q", e.Message, e.Hint, tc.msg)
			}
		})
	}

	// Too many entries.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for i := range maxArchiveEntries + 1 {
		_ = tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("d%d/", i), Typeflag: tar.TypeDir, Mode: 0o755})
	}
	_ = tw.Close()
	_, err := stageArchive(t.TempDir(), &buf)
	var e *Error
	if !errors.As(err, &e) || !strings.Contains(e.Message, "more than 16384 entries") {
		t.Errorf("error %v", err)
	}

	// The first entry of a name counts, as in go-containerregistry. A
	// global header with another name does not change the result.
	dir := t.TempDir()
	data := tarOf(t, tarEntry{typ: tar.TypeXGlobalHeader, body: "global"}, cfg, l, mf("c.json", []string{"a:1"}, "./l.tar"),
		tarEntry{name: "manifest.json", body: "not JSON"})
	got, err := stageArchive(dir, bytes.NewReader(data))
	if err != nil || len(got) != 1 || got[0] != "a:1" {
		t.Fatalf("tags %v, error %v", got, err)
	}
	staged, err := os.ReadFile(filepath.Join(dir, importArchiveFile))
	if err != nil || !bytes.Equal(staged, data) {
		t.Errorf("the staged file is not the stream: %v", err)
	}
	// The file must be new.
	if _, err := stageArchive(dir, bytes.NewReader(data)); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a second stage: %v", err)
	}
}

// writeLayoutBlob writes a blob of a staged layout and returns its
// descriptor.
func writeLayoutBlob(t *testing.T, dir string, mt types.MediaType, data []byte) v1.Descriptor {
	t.Helper()
	sum := sha256.Sum256(data)
	h := v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(sum[:])}
	p := filepath.Join(dir, filepath.FromSlash(layoutstage.BlobPrefix), h.Hex)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return v1.Descriptor{MediaType: mt, Digest: h, Size: int64(len(data))}
}

// writeLayoutIndex writes index.json of a staged layout.
func writeLayoutIndex(t *testing.T, dir string, ds ...v1.Descriptor) {
	t.Helper()
	data, err := json.Marshal(v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: ds})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, layoutstage.IndexFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// imageManifest returns an image manifest with a config of cfgSize bytes
// and n layers.
func imageManifest(t *testing.T, cfgSize int64, n int) []byte {
	t.Helper()
	mf := v1.Manifest{SchemaVersion: 2, MediaType: types.OCIManifestSchema1,
		Config: v1.Descriptor{MediaType: types.OCIConfigJSON, Size: cfgSize, Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("1", 64)}}}
	for i := range n {
		mf.Layers = append(mf.Layers, v1.Descriptor{MediaType: types.OCILayer, Size: 1,
			Digest: v1.Hash{Algorithm: "sha256", Hex: fmt.Sprintf("%064x", i)}})
	}
	data, err := json.Marshal(mf)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestCheckStagedLayout checks the limits of a staged OCI layout.
func TestCheckStagedLayout(t *testing.T) {
	// A good layout behind an index.
	dir := t.TempDir()
	m := writeLayoutBlob(t, dir, types.OCIManifestSchema1, imageManifest(t, 100, 2))
	idx, _ := json.Marshal(v1.IndexManifest{SchemaVersion: 2, Manifests: []v1.Descriptor{m, m}})
	d := writeLayoutBlob(t, dir, types.OCIImageIndex, idx)
	d.Annotations = map[string]string{annotationImageName: "registry.example/a:1"}
	writeLayoutIndex(t, dir, d)
	got, err := checkStagedLayout(dir)
	if err != nil || got != "registry.example/a:1" {
		t.Fatalf("name %q, error %v", got, err)
	}

	for _, tc := range []struct {
		name  string
		write func(t *testing.T, dir string)
		msg   string
	}{
		{"two images", func(t *testing.T, dir string) {
			m := writeLayoutBlob(t, dir, types.OCIManifestSchema1, imageManifest(t, 1, 1))
			writeLayoutIndex(t, dir, m, m)
		}, "must have one image"},
		{"large config", func(t *testing.T, dir string) {
			writeLayoutIndex(t, dir, writeLayoutBlob(t, dir, types.OCIManifestSchema1, imageManifest(t, maxImportConfig+1, 1)))
		}, "has more than 8388608 bytes"},
		{"many layers", func(t *testing.T, dir string) {
			writeLayoutIndex(t, dir, writeLayoutBlob(t, dir, types.OCIManifestSchema1, imageManifest(t, 1, maxImportLayers+1)))
		}, "the limit is 500"},
		{"many layers behind an index", func(t *testing.T, dir string) {
			m := writeLayoutBlob(t, dir, types.OCIManifestSchema1, imageManifest(t, 1, maxImportLayers+1))
			idx, _ := json.Marshal(v1.IndexManifest{SchemaVersion: 2, Manifests: []v1.Descriptor{m}})
			writeLayoutIndex(t, dir, writeLayoutBlob(t, dir, types.OCIImageIndex, idx))
		}, "the limit is 500"},
		{"deep indexes", func(t *testing.T, dir string) {
			d := writeLayoutBlob(t, dir, types.OCIManifestSchema1, imageManifest(t, 1, 1))
			for range layoutstage.MaxDepth + 1 {
				idx, _ := json.Marshal(v1.IndexManifest{SchemaVersion: 2, Manifests: []v1.Descriptor{d}})
				d = writeLayoutBlob(t, dir, types.OCIImageIndex, idx)
			}
			writeLayoutIndex(t, dir, d)
		}, "nested more than 4 levels"},
		{"large manifest", func(t *testing.T, dir string) {
			d := writeLayoutBlob(t, dir, types.OCIManifestSchema1, imageManifest(t, 1, 1))
			d.Size = layoutstage.MaxManifestBlob + 1
			writeLayoutIndex(t, dir, d)
		}, "has more than 4194304 bytes"},
		{"bad manifest", func(t *testing.T, dir string) {
			writeLayoutIndex(t, dir, writeLayoutBlob(t, dir, types.OCIManifestSchema1, []byte("[")))
		}, "is not valid"},
		{"bad index", func(t *testing.T, dir string) {
			writeLayoutIndex(t, dir, writeLayoutBlob(t, dir, types.OCIImageIndex, []byte("[")))
		}, "is not valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.write(t, dir)
			_, err := checkStagedLayout(dir)
			var e *Error
			if !errors.As(err, &e) || e.Code != CodeInvalid || !strings.Contains(e.Message, tc.msg) {
				t.Fatalf("error %v, want %q", err, tc.msg)
			}
		})
	}

	// A blob that does not have the size of its descriptor.
	dir = t.TempDir()
	d = writeLayoutBlob(t, dir, types.OCIManifestSchema1, imageManifest(t, 1, 1))
	d.Size--
	writeLayoutIndex(t, dir, d)
	if _, err := checkStagedLayout(dir); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Errorf("error %v", err)
	}
	// A missing blob.
	dir = t.TempDir()
	d.Digest.Hex = strings.Repeat("2", 64)
	writeLayoutIndex(t, dir, d)
	if _, err := checkStagedLayout(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v", err)
	}
}

// TestLayoutName checks the name of an image in an OCI layout.
func TestLayoutName(t *testing.T) {
	for _, tc := range []struct {
		ann  map[string]string
		want string
	}{
		{nil, ""},
		{map[string]string{annotationImageName: "a:1"}, "docker.io/library/a:1"},
		{map[string]string{annotationImageName: "a:1", annotationRefName: "b:2"}, "docker.io/library/a:1"},
		{map[string]string{annotationImageName: "Bad Name", annotationRefName: "b:2"}, "docker.io/library/b:2"},
		{map[string]string{annotationRefName: "latest"}, ""},
		{map[string]string{annotationRefName: "registry.example/x"}, "registry.example/x:latest"},
		{map[string]string{annotationRefName: "x@sha256:" + strings.Repeat("a", 64)}, ""},
		{map[string]string{annotationImageName: "oci-layout:/tmp/x:a"}, ""},
		{map[string]string{annotationImageName: "docker-archive:/tmp/x.tar"}, ""},
	} {
		if got := layoutName(tc.ann); got != tc.want {
			t.Errorf("layoutName(%v) = %q, want %q", tc.ann, got, tc.want)
		}
	}
}

// TestImportTemplateLimits checks the size limit and the free disk space.
func TestImportTemplateLimits(t *testing.T) {
	te := newImportEnv(t)
	img := importImage(t)
	archive := archiveOf(t, img, "a:1")
	lay := layoutOf(t, img, map[string]string{annotationImageName: "a:1"})

	old := importMaxBytes
	importMaxBytes = 2048
	t.Cleanup(func() { importMaxBytes = old })
	for _, tc := range []struct {
		format string
		data   []byte
	}{{ImportDockerArchive, archive}, {ImportOCILayout, lay}} {
		_, err := te.m.ImportTemplate(context.Background(), bytes.NewReader(tc.data), TemplateImportRequest{Format: tc.format})
		e := wantCode(t, err, CodeInvalid)
		if !strings.Contains(e.Message, "larger than the limit of 2.0 KiB") {
			t.Errorf("%s: message %q", tc.format, e.Message)
		}
		noStage(t, te)
	}
	importMaxBytes = old

	// Not enough free disk space at the start.
	te.mi.diskFree = func(string) (int64, error) { return 1 << 20, nil }
	_, err := te.m.ImportTemplate(context.Background(), bytes.NewReader(archive), TemplateImportRequest{Format: ImportDockerArchive})
	e := wantCode(t, err, CodeUnavailable)
	if !strings.Contains(e.Message, "not enough free disk space") {
		t.Errorf("message %q", e.Message)
	}
	noStage(t, te)
	// Room for the stream, but not for the copy in the store.
	te.mi.diskFree = func(string) (int64, error) { return importFreeMargin + 100, nil }
	_, err = te.m.ImportTemplate(context.Background(), bytes.NewReader(lay), TemplateImportRequest{Format: ImportOCILayout})
	wantCode(t, err, CodeUnavailable)
	noStage(t, te)
	// An unknown free space does not stop the import.
	te.mi.diskFree = func(string) (int64, error) { return 0, errors.New("statfs failed") }
	importOK(t, te, archive, TemplateImportRequest{Format: ImportDockerArchive})
}

// errReader returns its data, then an error.
type errReader struct {
	data []byte
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestImportReader checks the reader of the image stream.
func TestImportReader(t *testing.T) {
	ctx := context.Background()
	// The limit.
	b := &importReader{ctx: ctx, r: bytes.NewReader(make([]byte, 100)), limit: 10}
	n, err := io.Copy(io.Discard, b)
	if !errors.Is(err, errImportTooLarge) || n != 11 {
		t.Errorf("copied %d, error %v", n, err)
	}
	if _, err := b.Read(make([]byte, 1)); !errors.Is(err, errImportTooLarge) {
		t.Errorf("the error does not stay: %v", err)
	}
	// A stream of exactly the limit.
	b = &importReader{ctx: ctx, r: bytes.NewReader(make([]byte, 10)), limit: 10}
	if n, err := io.Copy(io.Discard, b); err != nil || n != 10 || b.err != nil {
		t.Errorf("copied %d, error %v, %v", n, err, b.err)
	}
	// The check of the free disk space comes at next bytes.
	calls := 0
	full := newError(CodeUnavailable, "", "not enough free disk space")
	b = &importReader{ctx: ctx, r: iotest.OneByteReader(bytes.NewReader(make([]byte, 100))), limit: 1000, next: 30,
		space: func() *Error {
			calls++
			return full
		}}
	if _, err := io.Copy(io.Discard, b); !errors.Is(err, full) || calls != 1 || b.n != 30 {
		t.Errorf("error %v after %d checks and %d bytes", err, calls, b.n)
	}
	// After a good check, the next check comes importCheckStep bytes later.
	calls = 0
	b = &importReader{ctx: ctx, r: iotest.OneByteReader(bytes.NewReader(make([]byte, 100))), limit: 1000, next: 30,
		space: func() *Error {
			calls++
			return nil
		}}
	if _, err := io.Copy(io.Discard, b); err != nil || calls != 1 || b.next != 30+importCheckStep {
		t.Errorf("error %v after %d checks, next %d", err, calls, b.next)
	}
	// A cancelled context.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	b = &importReader{ctx: cctx, r: bytes.NewReader(make([]byte, 10)), limit: 100}
	if _, err := b.Read(make([]byte, 10)); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	// An error of the client stream stays, io.EOF does not.
	b = &importReader{ctx: ctx, r: &errReader{data: []byte("abc"), err: io.EOF}, limit: 100}
	if _, err := io.ReadAll(b); err != nil || b.err != nil {
		t.Errorf("error %v, %v", err, b.err)
	}
}

// TestImportTemplateStreamErrors checks a client stream that fails or
// stops. The text of the error of the client does not show.
func TestImportTemplateStreamErrors(t *testing.T) {
	te := newImportEnv(t)
	img := importImage(t)
	const secret = "client-secret-error-text"
	for _, format := range []string{ImportDockerArchive, ImportOCILayout} {
		var data []byte
		if format == ImportDockerArchive {
			data = archiveOf(t, img, "a:1")
		} else {
			data = layoutOf(t, img, map[string]string{annotationImageName: "a:1"})
		}
		r := &errReader{data: data[:len(data)/2], err: errors.New(secret)}
		_, err := te.m.ImportTemplate(context.Background(), r, TemplateImportRequest{Format: format})
		e := wantCode(t, err, CodeUnavailable)
		if strings.Contains(e.Message, secret) || strings.Contains(e.Hint, secret) || e.Message != "the read of the image stream failed" {
			t.Errorf("%s: message %q", format, e.Message)
		}
		noStage(t, te)

		// The client goes away in the middle of the stream.
		ctx, cancel := context.WithCancel(context.Background())
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write(data[:len(data)/2])
			cancel()
			_ = pw.CloseWithError(context.Canceled)
		}()
		_, err = te.m.ImportTemplate(ctx, pr, TemplateImportRequest{Format: format})
		e = wantCode(t, err, CodeUnavailable)
		if !strings.Contains(e.Message, "the read of the image stream") {
			t.Errorf("%s: message %q", format, e.Message)
		}
		noStage(t, te)
	}
}

// blockUnpacker blocks each unpack until its context ends.
type blockUnpacker struct {
	started chan struct{}
	once    sync.Once
}

func (u *blockUnpacker) UnpackLayers(ctx context.Context, _ []string, _ string) error {
	u.once.Do(func() { close(u.started) })
	<-ctx.Done()
	return ctx.Err()
}

// withBlockingStore gives the manager a template store whose unpacks
// block.
func withBlockingStore(u *blockUnpacker) envOpt {
	return func(te *testEnv, o *Options) {
		tpl, err := templates.Open(filepath.Join(te.paths.DataDir, "blocking-templates"), u)
		if err != nil {
			te.t.Fatal(err)
		}
		te.tpl = tpl
		o.Templates = tpl
	}
}

// TestImportTemplateCancel cancels the operation while the store unpacks
// the image. The store keeps no template, and the staging folder goes
// away.
func TestImportTemplateCancel(t *testing.T) {
	u := &blockUnpacker{started: make(chan struct{})}
	te := newImportEnv(t, withBlockingStore(u))
	op, err := te.m.ImportTemplate(context.Background(), bytes.NewReader(archiveOf(t, importImage(t), "a:1")),
		TemplateImportRequest{Format: ImportDockerArchive})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-u.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the unpack did not start")
	}
	if n := len(importDirEntries(t, te)); n != 1 {
		t.Errorf("%d staging folders while the operation runs", n)
	}
	if _, err := te.m.CancelOperation(op.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	end := te.wait(op)
	if end.State != OpFailed || end.Err == nil || end.Err.Code != CodeConflict || end.Err.Message != "the operation was cancelled" {
		t.Fatalf("end %+v, error %+v", end, end.Err)
	}
	if _, err := te.tpl.Get("a:1"); !errors.Is(err, templates.ErrNotFound) {
		t.Errorf("the store has the template: %v", err)
	}
	noStage(t, te)
}

// TestImportTemplateTimeout stops an operation that takes too long.
func TestImportTemplateTimeout(t *testing.T) {
	u := &blockUnpacker{started: make(chan struct{})}
	te := newImportEnv(t, withBlockingStore(u))
	old := importTimeout
	importTimeout = 50 * time.Millisecond
	t.Cleanup(func() { importTimeout = old })
	op, err := te.m.ImportTemplate(context.Background(), bytes.NewReader(layoutOf(t, importImage(t), nil)),
		TemplateImportRequest{Format: ImportOCILayout, Tag: "slow:1"})
	if err != nil {
		t.Fatal(err)
	}
	end := te.wait(op)
	if end.State != OpFailed || end.Err == nil || end.Err.Code != CodeUnavailable || !strings.Contains(end.Err.Message, "did not finish") {
		t.Fatalf("end %+v, error %+v", end, end.Err)
	}
	noStage(t, te)
}

// TestImportTemplateStages checks the staging folders: the limit of
// imports at the same time, the removal of old folders, and a folder of a
// running import that stays.
func TestImportTemplateStages(t *testing.T) {
	te := newImportEnv(t)
	img := importImage(t)
	dir := te.paths.ImportDir()

	// Folders of an earlier process go away. Other folders stay.
	for _, p := range []string{"template-old1/blobs", "template-old2", "sandbox-other"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "template-old1", "blobs", "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	importOK(t, te, archiveOf(t, img, "a:1"), TemplateImportRequest{Format: ImportDockerArchive})
	if got := importDirEntries(t, te); len(got) != 1 || got[0] != "sandbox-other" {
		t.Errorf("import folder %v", got)
	}

	// The limit of imports at the same time.
	importStages.Lock()
	var fake []string
	for i := range maxImportStages {
		p := filepath.Join(dir, fmt.Sprintf("template-running%d", i))
		importStages.m[p] = true
		fake = append(fake, p)
	}
	importStages.Unlock()
	_, err := te.m.ImportTemplate(context.Background(), bytes.NewReader(archiveOf(t, img, "a:1")), TemplateImportRequest{Format: ImportDockerArchive})
	e := wantCode(t, err, CodeUnavailable)
	if !strings.Contains(e.Message, "the limit is 4") {
		t.Errorf("message %q", e.Message)
	}
	importStages.Lock()
	for _, p := range fake {
		delete(importStages.m, p)
	}
	importStages.Unlock()

	// The folder of an import that reads its stream stays while another
	// import starts and fails.
	data := archiveOf(t, img, "b:1")
	pr, pw := io.Pipe()
	type result struct {
		op  *Operation
		err error
	}
	res := make(chan result, 1)
	go func() {
		op, err := te.m.ImportTemplate(context.Background(), pr, TemplateImportRequest{Format: ImportDockerArchive})
		res <- result{op, err}
	}()
	if _, err := pw.Write(data[:1024]); err != nil {
		t.Fatal(err)
	}
	var running []string
	for _, n := range importDirEntries(t, te) {
		if strings.HasPrefix(n, importStagePrefix) {
			running = append(running, n)
		}
	}
	if len(running) != 1 {
		t.Fatalf("staging folders %v", running)
	}
	if _, err := te.m.ImportTemplate(context.Background(), strings.NewReader("bad"), TemplateImportRequest{Format: ImportDockerArchive, Tag: "c:1"}); err == nil {
		t.Fatal("a bad stream was imported")
	}
	if _, err := os.Stat(filepath.Join(dir, running[0])); err != nil {
		t.Errorf("the folder of the running import: %v", err)
	}
	go func() {
		_, _ = pw.Write(data[1024:])
		_ = pw.Close()
	}()
	r := <-res
	end := te.mustOp(r.op, r.err)
	if end.Target != "docker.io/library/b:1" {
		t.Errorf("target %s", end.Target)
	}
	noStage(t, te)
	importStages.Lock()
	left := len(importStages.m)
	importStages.Unlock()
	if left != 0 {
		t.Errorf("%d staging folders are still registered", left)
	}
}

// FuzzImportArchive checks the checks of a Docker archive with any data.
func FuzzImportArchive(f *testing.F) {
	img := importImage(f)
	f.Add(archiveOf(f, img, "a:1"))
	f.Add(tarOf(f, tarEntry{name: "c.json", body: "{}"}, tarEntry{name: "l", typ: tar.TypeSymlink, link: "c.json"},
		tarEntry{name: "manifest.json", body: manifestJSON("c.json", []string{"a:1"}, "l")}))
	f.Add(tarOf(f, tarEntry{name: "manifest.json", body: `[{"Config":"../x","Layers":["/","."]}]`}))
	f.Add([]byte("not a tar stream"))
	f.Fuzz(func(t *testing.T, data []byte) {
		tags, err := stageArchive(t.TempDir(), bytes.NewReader(data))
		if err != nil {
			var e *Error
			if !errors.As(err, &e) || e.Code != CodeInvalid {
				t.Fatalf("error %v (%T), want CodeInvalid", err, err)
			}
			return
		}
		if len(tags) > maxArchiveTags {
			t.Fatalf("%d tags", len(tags))
		}
		names, xerr := archiveNames(tags)
		if xerr == nil {
			for _, n := range names {
				if again, err := importRef(n); err != nil || again != n {
					t.Fatalf("name %q is not in its normal form: %q, %v", n, again, err)
				}
			}
		}
	})
}

// FuzzImportLayout checks the limits of a staged OCI layout with any
// manifest, and the name from any annotation.
func FuzzImportLayout(f *testing.F) {
	f.Add([]byte(`{"schemaVersion":2,"config":{"size":10},"layers":[]}`), false, "a:1")
	f.Add([]byte(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.index.v1+json","size":2,"digest":"sha256:`+
		strings.Repeat("0", 64)+`"}]}`), true, "latest")
	f.Add([]byte("["), true, "oci-layout:/x")
	f.Fuzz(func(t *testing.T, manifest []byte, index bool, ann string) {
		if len(manifest) > layoutstage.MaxManifestBlob {
			return
		}
		dir := t.TempDir()
		mt := types.OCIManifestSchema1
		if index {
			mt = types.OCIImageIndex
		}
		d := writeLayoutBlob(t, dir, mt, manifest)
		d.Annotations = map[string]string{annotationImageName: ann, annotationRefName: ann}
		writeLayoutIndex(t, dir, d)
		got, err := checkStagedLayout(dir)
		if err != nil {
			return
		}
		if got != "" {
			if again, err := importRef(got); err != nil || again != got {
				t.Fatalf("name %q is not in its normal form: %q, %v", got, again, err)
			}
		}
	})
}
