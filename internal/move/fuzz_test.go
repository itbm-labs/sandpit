package move

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
)

// fuzzLimits are small limits, so that the fuzzer reaches them.
var fuzzLimits = Limits{
	MaxManifest:      64 << 10,
	MaxTemplateFiles: 16,
	MaxTemplateBytes: 1 << 20,
	MaxLayerBytes:    1 << 20,
	MaxLayerEntries:  64,
	MaxDiskBytes:     1 << 20,
}

// packageError tells if err matches an error of the package.
func packageError(err error) bool {
	return errors.Is(err, ErrFormat) || errors.Is(err, ErrLimit) || errors.Is(err, ErrTruncated)
}

func FuzzReadBundle(f *testing.F) {
	tmpl, digest, blobBytes := testTemplate(f)
	m := testManifest(DiskFormatLayer, DiskFormatImage)
	m.Sandbox.Template.Digest = digest
	m.TemplateBytes = blobBytes
	f.Add(writeBundle(f, m, tmpl, testLayer()))
	f.Add(writeBundle(f, testManifest(DiskFormatLayer), nil, nil))

	dm := testManifest(DiskFormatImage)
	dm.Disk.ImageBytes = 4 * ExtentAlign
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Manifest(dm); err != nil {
		f.Fatal(err)
	}
	if err := w.DiskExtent(ExtentAlign, ExtentAlign, bytes.NewReader(pattern(ExtentAlign, 1))); err != nil {
		f.Fatal(err)
	}
	if err := w.DiskExtent(3*ExtentAlign, ExtentAlign, bytes.NewReader(pattern(ExtentAlign, 7))); err != nil {
		f.Fatal(err)
	}
	if err := w.Close(); err != nil {
		f.Fatal(err)
	}
	f.Add(buf.Bytes())
	f.Add(rawBundle(f, manifestMember(f, dm), endMember(f, End{})))
	f.Add(rawBundle(f, manifestMember(f, testManifest(DiskFormatLayer)),
		member{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: RootfsPrefix + "a", Linkname: "../../x"}},
		endMember(f, End{Entries: 1})))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		r := NewReader(bytes.NewReader(data), fuzzLimits)
		var seen End
		var next int64
		form := ""
		for i := 0; ; i++ {
			p, err := r.Next()
			if errors.Is(err, io.EOF) {
				e := r.End()
				if e == nil {
					t.Fatal("no end after io.EOF")
				}
				counts := *e
				counts.DiskFormat = ""
				if counts != seen {
					t.Fatalf("end = %+v, the parts give %+v", e, seen)
				}
				if form != "" && e.DiskFormat != form || form == "" && e.DiskFormat != "" && !r.Manifest().Disk.Has(e.DiskFormat) {
					t.Fatalf("the end has the disk form %q, the parts give %q", e.DiskFormat, form)
				}
				if _, err := r.Next(); !errors.Is(err, io.EOF) {
					t.Fatalf("Next after io.EOF: %v", err)
				}
				return
			}
			if err != nil {
				if !packageError(err) {
					t.Fatalf("the error %v matches no error of the package", err)
				}
				if _, err2 := r.Next(); err2 != err {
					t.Fatalf("Next after the error %v gives %v", err, err2)
				}
				return
			}
			if (i == 0) != (p.Kind == PartManifest) {
				t.Fatalf("part %d has the kind %v", i, p.Kind)
			}
			n, err := io.Copy(io.Discard, p.Data)
			if err != nil {
				if !packageError(err) {
					t.Fatalf("the data error %v matches no error of the package", err)
				}
				return
			}
			if n != p.Size {
				t.Fatalf("the part has %d bytes of data, but its size is %d", n, p.Size)
			}
			switch p.Kind {
			case PartManifest:
				if p.Manifest == nil || p.Manifest.Validate() != nil {
					t.Fatal("the manifest part has no valid manifest")
				}
				continue
			case PartTemplate:
				if layoutstage.CheckName(p.Name) != nil {
					t.Fatalf("the template name %q is not allowed", p.Name)
				}
				if templateLimit(p.Name) == 0 {
					seen.TemplateBytes += p.Size
					if seen.TemplateBytes > fuzzLimits.MaxTemplateBytes || seen.TemplateBytes > r.Manifest().TemplateBytes {
						t.Fatalf("the template blobs have %d bytes", seen.TemplateBytes)
					}
				}
			case PartRootfs:
				form = DiskFormatLayer
				if err := layerEntry(p.Header); err != nil {
					t.Fatalf("the layer entry is not allowed: %v", err)
				}
				if p.Header.Typeflag == tar.TypeReg {
					seen.LayerBytes += p.Size
				}
				if seen.LayerBytes > fuzzLimits.MaxLayerBytes {
					t.Fatalf("the layer has %d bytes", seen.LayerBytes)
				}
			case PartDisk:
				form = DiskFormatImage
				img := r.Manifest().Disk.ImageBytes
				if p.Offset%ExtentAlign != 0 || p.Size <= 0 || p.Size%ExtentAlign != 0 || p.Offset < next || p.Offset+p.Size > img || img > fuzzLimits.MaxDiskBytes {
					t.Fatalf("the extent at %d with %d bytes is not valid for an image of %d bytes", p.Offset, p.Size, img)
				}
				next = p.Offset + p.Size
				seen.DiskBytes += p.Size
			default:
				t.Fatalf("part %d has the kind %v", i, p.Kind)
			}
			seen.Entries++
		}
	})
}

func FuzzManifest(f *testing.F) {
	for _, m := range []*Manifest{testManifest(DiskFormatLayer), testManifest(DiskFormatLayer, DiskFormatImage), testManifest(DiskFormatImage)} {
		b, err := EncodeManifest(m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte(`{"format":"sandpit-move/1","source":{"daemon_id":"d","version":"v","os":"linux","arch":"arm64","backend":"microvm"},` +
		`"sandbox":{"name":"n","agent":"a","mode":"review","template":{"ref":"t"},"resources":{},"created_at":"2026-01-02T03:04:05.123+01:00"},` +
		`"disk":{"formats":["disk-image"],"layer_bytes":0,"image_bytes":8192},"extensions":{"kit":{"refs":[{"ref":"k"}],"lock":"{}"},"zeta":{}}}`))
	f.Add([]byte(`{"format":"sandpit-move/1","extensions":[]}`))
	f.Add([]byte(`{"format":"sandpit-move/1","extensions":{"agent":{"model":{"provider":"ollama","name":"coder","base_url":"http://localhost:1"},"ask":true}}}`))
	f.Add([]byte(`{}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := ParseManifest(data)
		if err != nil {
			if !errors.Is(err, ErrFormat) && !errors.Is(err, ErrLimit) {
				t.Fatalf("the error %v matches no error of ParseManifest", err)
			}
			return
		}
		enc, err := EncodeManifest(m)
		if m.Extensions != nil && len(m.Extensions.Unknown) > 0 {
			if !errors.Is(err, ErrFormat) {
				t.Fatalf("EncodeManifest with unknown extensions: %v", err)
			}
			return
		}
		if errors.Is(err, ErrLimit) {
			// The JSON escapes of EncodeManifest can make the text longer.
			return
		}
		if err != nil {
			t.Fatalf("EncodeManifest of a parsed manifest: %v", err)
		}
		m2, err := ParseManifest(enc)
		if err != nil {
			t.Fatalf("ParseManifest of an encoded manifest: %v\n%s", err, enc)
		}
		enc2, err := EncodeManifest(m2)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(enc, enc2) {
			t.Fatalf("the manifest changes:\n%s\n%s", enc, enc2)
		}
	})
}

// spread returns a buffer with the bytes of data at a distance that does
// not divide ExtentAlign, so that a short input reaches many blocks.
func spread(data []byte) []byte {
	const hop = 977
	b := make([]byte, len(data)*hop)
	for i, c := range data {
		b[i*hop] = c
	}
	return b
}

func FuzzDiskExtent(f *testing.F) {
	f.Add("0000000000001000", int64(4096), int64(4096), int64(0), int64(1<<20), []byte{0, 1, 0, 0, 0, 0, 0, 2})
	f.Add("00000000000000ff", int64(4095), int64(4096), int64(0), int64(8192), []byte{1})
	f.Add("FFFFFFFFFFFFFFFF", int64(1<<41), int64(4096), int64(1<<41), int64(1<<41), []byte{})
	f.Add("0000020000000000", int64(-4096), int64(1<<62), int64(8192), int64(MaxDiskBytes), bytes.Repeat([]byte{0, 0, 0, 0, 0, 9}, 20))

	f.Fuzz(func(t *testing.T, name string, off, size, next, image int64, data []byte) {
		if o, err := parseExtentName(name); err == nil {
			if o < 0 || o > MaxDiskBytes || extentName(o) != DiskPrefix+name {
				t.Fatalf("the name %q gives the offset %d", name, o)
			}
		}
		if err := checkExtent(off, size, next, image); err == nil {
			if off%ExtentAlign != 0 || size <= 0 || size%ExtentAlign != 0 || off < next || size > image || off > image-size {
				t.Fatalf("the extent at %d with %d bytes after %d in %d bytes is accepted", off, size, next, image)
			}
		}

		if len(data) > 256 {
			data = data[:256]
		}
		for _, buf := range [][]byte{data, spread(data)} {
			var ranges []span
			var exts []Extent
			j := &joiner{size: int64(len(buf)), fn: func(e Extent) error { exts = append(exts, e); return nil }}
			err := zeroRanges(bytes.NewReader(buf), int64(len(buf)), func(o, e int64) error {
				ranges = append(ranges, span{o, e})
				return j.add(o, e)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := j.flush(); err != nil {
				t.Fatal(err)
			}
			if n := naiveRanges(buf); len(n)+len(ranges) > 0 && !equalSpans(n, ranges) {
				t.Fatalf("ranges = %v, the naive scan gives %v", ranges, n)
			}
			checkExtents(t, buf, exts)

			at := int64(len(name)) * 3
			dst := &memWriterAt{}
			if err := WriteSparse(dst, at, bytes.NewReader(buf), int64(len(buf))); err != nil {
				t.Fatal(err)
			}
			got := dst.buf
			if want := at + int64(len(buf)); int64(len(got)) < want {
				got = append(got, make([]byte, want-int64(len(got)))...)
			}
			if !bytes.Equal(got[at:], buf) {
				t.Fatal("WriteSparse did not write the same data")
			}
		}
	})
}

// equalSpans tells if a and b have the same ranges.
func equalSpans(a, b []span) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
