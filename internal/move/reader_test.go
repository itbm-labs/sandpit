package move

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
)

// member is a raw member of a test bundle.
type member struct {
	hdr  tar.Header
	data []byte
}

func reg(name string, data []byte) member {
	return member{hdr: tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data))}, data: data}
}

func manifestMember(t testing.TB, m *Manifest) member {
	t.Helper()
	b, err := EncodeManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	return reg(ManifestName, b)
}

func endMember(t testing.TB, e End) member {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return reg(EndName, b)
}

// rawBundle writes the members as a tar stream. It does not check them.
func rawBundle(t testing.TB, members ...member) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, mb := range members {
		h := mb.hdr
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatalf("write %q: %v", h.Name, err)
		}
		if _, err := tw.Write(mb.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// readAll reads all parts and their data, and returns the first error, or
// nil at io.EOF.
func readAll(data []byte, l Limits) error {
	r := NewReader(bytes.NewReader(data), l)
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if _, err2 := r.Next(); err2 != err {
				return fmt.Errorf("Next after the error %v gives %v", err, err2)
			}
			return err
		}
		if _, err := io.Copy(io.Discard, p.Data); err != nil {
			return err
		}
	}
}

func TestReaderRefuses(t *testing.T) {
	layerM := testManifest(DiskFormatLayer)
	diskM := testManifest(DiskFormatImage)
	bothM := testManifest(DiskFormatLayer, DiskFormatImage)
	tmplM := testManifest(DiskFormatLayer)
	tmplM.TemplateBytes = 100
	ml := manifestMember(t, layerM)
	md := manifestMember(t, diskM)
	mb := manifestMember(t, bothM)
	mt := manifestMember(t, tmplM)
	blob := []byte("0123456789")
	blobName := TemplatePrefix + layoutstage.BlobPrefix + sha(blob)
	block := make([]byte, ExtentAlign)
	ext := func(off int64, n int) member { return reg(extentName(off), make([]byte, n)) }
	end := func(e End) member { return endMember(t, e) }
	valid := rawBundle(t, ml, reg(RootfsPrefix+"a.txt", []byte("hello world")), end(End{Entries: 1, LayerBytes: 11}))
	if err := readAll(valid, Limits{}); err != nil {
		t.Fatalf("valid bundle: %v", err)
	}
	cases := []struct {
		name string
		data []byte
		lim  Limits
		want error
	}{
		{"empty", nil, Limits{}, ErrTruncated},
		{"not tar", bytes.Repeat([]byte("not a tar stream "), 64), Limits{}, ErrFormat},
		{"no manifest first", rawBundle(t, reg(TemplatePrefix+"oci-layout", []byte("{}")), ml), Limits{}, ErrFormat},
		{"manifest symlink", rawBundle(t, member{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: ManifestName, Linkname: "/etc/passwd"}}), Limits{}, ErrFormat},
		{"manifest not JSON", rawBundle(t, reg(ManifestName, []byte("{"))), Limits{}, ErrFormat},
		{"manifest format", rawBundle(t, reg(ManifestName, []byte(`{"format":"sandpit-move/2"}`))), Limits{}, ErrFormat},
		{"manifest limit", rawBundle(t, ml), Limits{MaxManifest: 100}, ErrLimit},
		{"manifest too large", rawBundle(t, reg(ManifestName, bytes.Repeat([]byte(" "), MaxManifest+1))), Limits{}, ErrLimit},
		{"no end", rawBundle(t, ml, reg(RootfsPrefix+"a", nil)), Limits{}, ErrTruncated},
		{"cut in data", valid[:1536+200], Limits{}, ErrTruncated},
		{"end counts", rawBundle(t, ml, reg(RootfsPrefix+"a", nil), end(End{Entries: 2})), Limits{}, ErrTruncated},
		{"end bytes", rawBundle(t, ml, reg(RootfsPrefix+"a", []byte("x")), end(End{Entries: 1})), Limits{}, ErrTruncated},
		{"end unknown field", rawBundle(t, ml, reg(EndName, []byte(`{"entries":0,"x":1}`))), Limits{}, ErrFormat},
		{"end not JSON", rawBundle(t, ml, reg(EndName, []byte(`{`))), Limits{}, ErrFormat},
		{"end too large", rawBundle(t, ml, reg(EndName, bytes.Repeat([]byte(" "), maxEnd+1))), Limits{}, ErrLimit},
		{"member after end", rawBundle(t, ml, end(End{}), reg(RootfsPrefix+"a", nil)), Limits{}, ErrFormat},
		{"end form unknown", rawBundle(t, ml, end(End{DiskFormat: "qcow2"})), Limits{}, ErrFormat},
		{"end form not the members", rawBundle(t, mb, reg(RootfsPrefix+"a", nil), end(End{Entries: 1, DiskFormat: DiskFormatImage})), Limits{}, ErrFormat},
		{"end form not in the manifest", rawBundle(t, ml, end(End{DiskFormat: DiskFormatImage})), Limits{}, ErrFormat},
		{"end form image limit", rawBundle(t, md, end(End{DiskFormat: DiskFormatImage})), Limits{MaxDiskBytes: 1 << 19}, ErrLimit},
		{"unknown member", rawBundle(t, ml, reg("etc/passwd", nil), end(End{Entries: 1})), Limits{}, ErrFormat},
		{"two manifests", rawBundle(t, ml, ml, end(End{})), Limits{}, ErrFormat},
		{"global header", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "x"}}}, end(End{})), Limits{}, ErrFormat},

		{"template dot dot", rawBundle(t, mt, reg(TemplatePrefix+"../oci-layout", []byte("{}"))), Limits{}, ErrFormat},
		{"template escape", rawBundle(t, mt, reg(TemplatePrefix+"blobs/sha256/../../../../etc/passwd", []byte("x"))), Limits{}, ErrFormat},
		{"template other file", rawBundle(t, mt, reg(TemplatePrefix+"manifest.json", []byte("[]"))), Limits{}, ErrFormat},
		{"template folder", rawBundle(t, mt, member{hdr: tar.Header{Typeflag: tar.TypeDir, Name: TemplatePrefix + "blobs/"}}), Limits{}, ErrFormat},
		{"template symlink", rawBundle(t, mt, member{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: TemplatePrefix + "index.json", Linkname: "/etc/passwd"}}), Limits{}, ErrFormat},
		{"template hard link", rawBundle(t, mt, member{hdr: tar.Header{Typeflag: tar.TypeLink, Name: TemplatePrefix + "index.json", Linkname: ManifestName}}), Limits{}, ErrFormat},
		{"template twice", rawBundle(t, mt, reg(blobName, blob), reg(blobName, blob)), Limits{}, ErrFormat},
		{"template after layer", rawBundle(t, mt, reg(RootfsPrefix+"a", nil), reg(blobName, blob)), Limits{}, ErrFormat},
		{"template over manifest", rawBundle(t, ml, reg(blobName, blob)), Limits{}, ErrLimit},
		{"template over limit", rawBundle(t, mt, reg(blobName, blob)), Limits{MaxTemplateBytes: 5}, ErrLimit},
		{"template files limit", rawBundle(t, mt, reg(TemplatePrefix+"oci-layout", nil), reg(TemplatePrefix+"index.json", nil)), Limits{MaxTemplateFiles: 1}, ErrLimit},
		{"template index limit", rawBundle(t, mt, reg(TemplatePrefix+"index.json", make([]byte, layoutstage.MaxIndex+1))), Limits{}, ErrLimit},

		{"layer dot dot", rawBundle(t, ml, reg(RootfsPrefix+"../x", nil)), Limits{}, ErrFormat},
		{"layer inner dot dot", rawBundle(t, ml, reg(RootfsPrefix+"a/../../x", nil)), Limits{}, ErrFormat},
		{"layer absolute", rawBundle(t, ml, reg(RootfsPrefix+"/etc/passwd", nil)), Limits{}, ErrFormat},
		{"layer not clean", rawBundle(t, ml, reg(RootfsPrefix+"a//b", nil)), Limits{}, ErrFormat},
		{"layer dot", rawBundle(t, ml, reg(RootfsPrefix+"./a", nil)), Limits{}, ErrFormat},
		{"layer top", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeDir, Name: RootfsPrefix}}), Limits{}, ErrFormat},
		{"layer file slash", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: RootfsPrefix + "a/", Linkname: "b"}}), Limits{}, ErrFormat},
		{"layer long name", rawBundle(t, ml, reg(RootfsPrefix+strings.Repeat("a/", MaxPath/2+1)+"b", nil)), Limits{}, ErrFormat},
		{"layer hard link dot dot", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeLink, Name: RootfsPrefix + "a", Linkname: "../../etc/shadow"}}), Limits{}, ErrFormat},
		{"layer hard link absolute", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeLink, Name: RootfsPrefix + "a", Linkname: "/etc/shadow"}}), Limits{}, ErrFormat},
		{"layer symlink no target", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: RootfsPrefix + "a"}}), Limits{}, ErrFormat},
		{"layer contiguous", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeCont, Name: RootfsPrefix + "a"}}), Limits{}, ErrFormat},
		{"layer without form", rawBundle(t, md, reg(RootfsPrefix+"a", nil)), Limits{}, ErrFormat},
		{"layer then disk", rawBundle(t, mb, reg(RootfsPrefix+"a", nil), ext(0, ExtentAlign)), Limits{}, ErrFormat},
		{"layer entries limit", rawBundle(t, ml, reg(RootfsPrefix+"a", nil), reg(RootfsPrefix+"b", nil)), Limits{MaxLayerEntries: 1}, ErrLimit},
		{"layer bytes limit", rawBundle(t, ml, reg(RootfsPrefix+"a", []byte("12345")), reg(RootfsPrefix+"b", []byte("678"))), Limits{MaxLayerBytes: 7}, ErrLimit},

		{"disk short name", rawBundle(t, md, reg(DiskPrefix+"1000", block)), Limits{}, ErrFormat},
		{"disk upper case", rawBundle(t, md, reg(DiskPrefix+"000000000000F000", block)), Limits{}, ErrFormat},
		{"disk not hex", rawBundle(t, md, reg(DiskPrefix+"00000000000000xz", block)), Limits{}, ErrFormat},
		{"disk huge offset", rawBundle(t, md, reg(DiskPrefix+"ffffffffffff0000", block)), Limits{}, ErrFormat},
		{"disk folder", rawBundle(t, md, member{hdr: tar.Header{Typeflag: tar.TypeDir, Name: DiskPrefix + "0000000000000000/"}}), Limits{}, ErrFormat},
		{"disk unaligned offset", rawBundle(t, md, ext(512, ExtentAlign)), Limits{}, ErrFormat},
		{"disk unaligned size", rawBundle(t, md, ext(0, 100)), Limits{}, ErrFormat},
		{"disk empty extent", rawBundle(t, md, ext(0, 0)), Limits{}, ErrFormat},
		{"disk overlap", rawBundle(t, md, ext(0, 2*ExtentAlign), ext(ExtentAlign, ExtentAlign)), Limits{}, ErrFormat},
		{"disk not rising", rawBundle(t, md, ext(2*ExtentAlign, ExtentAlign), ext(0, ExtentAlign)), Limits{}, ErrFormat},
		{"disk after image", rawBundle(t, md, ext(1<<20, ExtentAlign)), Limits{}, ErrFormat},
		{"disk across end", rawBundle(t, md, ext(1<<20-ExtentAlign, 2*ExtentAlign)), Limits{}, ErrFormat},
		{"disk image limit", rawBundle(t, md, ext(0, ExtentAlign)), Limits{MaxDiskBytes: 1 << 19}, ErrLimit},
		{"disk without form", rawBundle(t, ml, ext(0, ExtentAlign)), Limits{}, ErrFormat},
		{"disk then layer", rawBundle(t, mb, ext(0, ExtentAlign), reg(RootfsPrefix+"a", nil)), Limits{}, ErrFormat},
		{"disk then template", rawBundle(t, md, ext(0, ExtentAlign), reg(TemplatePrefix+"oci-layout", nil)), Limits{}, ErrFormat},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := readAll(c.data, c.lim)
			t.Log(err)
			if !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
		})
	}
}

func TestReaderAccepts(t *testing.T) {
	ml := manifestMember(t, testManifest(DiskFormatLayer))
	md := manifestMember(t, testManifest(DiskFormatImage))
	cases := []struct {
		name string
		data []byte
	}{
		{"absolute symlink", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: RootfsPrefix + "bin/sh", Linkname: "/usr/bin/dash"}}, endMember(t, End{Entries: 1}))},
		{"relative symlink up", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: RootfsPrefix + "a/b", Linkname: "../../c"}}, endMember(t, End{Entries: 1}))},
		{"folder with slash", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeDir, Name: RootfsPrefix + "a/"}}, endMember(t, End{Entries: 1}))},
		{"whiteout", rawBundle(t, ml, reg(RootfsPrefix+"a/.wh.b", nil), endMember(t, End{Entries: 1}))},
		{"device", rawBundle(t, ml, member{hdr: tar.Header{Typeflag: tar.TypeChar, Name: RootfsPrefix + "dev/null", Devmajor: 1, Devminor: 3}}, endMember(t, End{Entries: 1}))},
		{"last extent", rawBundle(t, md, reg(extentName(1<<20-ExtentAlign), make([]byte, ExtentAlign)), endMember(t, End{Entries: 1, DiskBytes: ExtentAlign}))},
		{"trailing zero blocks", append(rawBundle(t, ml, endMember(t, End{})), make([]byte, 4096)...)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := readAll(c.data, Limits{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReaderDataTruncated(t *testing.T) {
	data := rawBundle(t, manifestMember(t, testManifest(DiskFormatLayer)), reg(RootfsPrefix+"a", bytes.Repeat([]byte("x"), 4000)))
	r := NewReader(bytes.NewReader(data[:2048+1000]), Limits{})
	r.Next()
	p, err := r.Next()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(p.Data); !errors.Is(err, ErrTruncated) {
		t.Fatalf("read = %v, want ErrTruncated", err)
	}
}

func TestReaderUnderlyingError(t *testing.T) {
	boom := errors.New("connection reset")
	data := rawBundle(t, manifestMember(t, testManifest(DiskFormatLayer)))
	r := NewReader(io.MultiReader(bytes.NewReader(data[:1024]), errReader{boom}), Limits{})
	_, err := r.Next()
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want %v", err, boom)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestLimitsNormal(t *testing.T) {
	d := DefaultLimits()
	if got := (Limits{}).normal(); got != d {
		t.Fatalf("zero limits = %+v", got)
	}
	big := Limits{MaxManifest: 1 << 40, MaxTemplateFiles: 1 << 30, MaxTemplateBytes: 1 << 62, MaxLayerBytes: 1 << 62, MaxLayerEntries: 1 << 62, MaxDiskBytes: 1 << 62}
	if got := big.normal(); got != d {
		t.Fatalf("large limits = %+v", got)
	}
	small := Limits{MaxManifest: 1, MaxTemplateFiles: 1, MaxTemplateBytes: 1, MaxLayerBytes: 1, MaxLayerEntries: 1, MaxDiskBytes: 1}
	if got := small.normal(); got != small {
		t.Fatalf("small limits = %+v", got)
	}
}

func TestEndDiskFormat(t *testing.T) {
	read := func(t *testing.T, data []byte) *End {
		t.Helper()
		r := NewReader(bytes.NewReader(data), Limits{})
		for {
			p, err := r.Next()
			if errors.Is(err, io.EOF) {
				return r.End()
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(io.Discard, p.Data); err != nil {
				t.Fatal(err)
			}
		}
	}
	both := testManifest(DiskFormatLayer, DiskFormatImage)

	// A layer with no entries: the Writer gets only the top folder.
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Manifest(both); err != nil {
		t.Fatal(err)
	}
	if err := w.RootfsEntry(&tar.Header{Typeflag: tar.TypeDir, Name: "./"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if e := read(t, buf.Bytes()); e.DiskFormat != DiskFormatLayer || e.Entries != 0 {
		t.Fatalf("empty layer: end = %+v", e)
	}

	// A disk image with no data.
	f, err := CreateSparse(filepath.Join(t.TempDir(), "disk.img"), both.Disk.ImageBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf.Reset()
	w = NewWriter(&buf)
	if err := w.Manifest(both); err != nil {
		t.Fatal(err)
	}
	if err := w.DiskFile(f); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if e := read(t, buf.Bytes()); e.DiskFormat != DiskFormatImage || e.Entries != 0 {
		t.Fatalf("empty disk image: end = %+v", e)
	}

	// No disk.
	if e := read(t, writeBundle(t, both, nil, nil)); e.DiskFormat != "" {
		t.Fatalf("no disk: end = %+v", e)
	}

	// An end member with no disk form: the Reader fills it from the
	// members.
	data := rawBundle(t, manifestMember(t, both), reg(RootfsPrefix+"a", nil), endMember(t, End{Entries: 1}))
	if e := read(t, data); e.DiskFormat != DiskFormatLayer {
		t.Fatalf("filled form: end = %+v", e)
	}
}
