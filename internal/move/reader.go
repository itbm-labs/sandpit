package move

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
)

// PartKind tells what a Part is.
type PartKind int

// The kinds of a Part.
const (
	// PartManifest is the manifest. It is always the first part.
	PartManifest PartKind = iota + 1
	// PartTemplate is a file of the template layout.
	PartTemplate
	// PartRootfs is an entry of the layer.
	PartRootfs
	// PartDisk is an extent of the disk image.
	PartDisk
)

// Part is one member of a bundle.
type Part struct {
	Kind PartKind
	// Manifest is the checked manifest, for PartManifest.
	Manifest *Manifest
	// Name is the name of the part without its prefix: the name in the
	// layout for PartTemplate (for example "blobs/sha256/<hex>"), and the
	// name in the layer for PartRootfs. The name of a layer entry comes
	// from the guest: do not show it without cleaning it.
	Name string
	// Header is the tar header of a layer entry, for PartRootfs. Its name
	// is relative to the top folder of the layer, and its format is PAX.
	Header *tar.Header
	// Offset is the offset of the extent in the disk image, for PartDisk.
	Offset int64
	// Size is the number of bytes of Data.
	Size int64
	// Data reads the content of the part: the JSON text of the manifest
	// for PartManifest. It is valid until the next call of Next. It is empty for a layer entry that is not a regular file.
	// When the stream ends early, a read gives an error that matches
	// ErrTruncated.
	Data io.Reader
}

// Reader reads a move bundle and checks it. A Reader is not safe for
// concurrent use.
type Reader struct {
	tr   *tar.Reader
	lim  Limits
	m    *Manifest
	part part
	// templateNames holds the names of the template files.
	templateNames map[string]bool
	layerEntries  int64
	next          int64
	seen          End
	end           *End
	err           error
}

// NewReader returns a Reader of the bundle in r with the limits l. It does
// not read r until the first call of Next.
func NewReader(r io.Reader, l Limits) *Reader {
	return &Reader{tr: tar.NewReader(r), lim: l.normal(), templateNames: map[string]bool{}}
}

// Manifest returns the manifest after the first call of Next, or nil.
func (r *Reader) Manifest() *Manifest { return r.m }

// End returns the content of the end member after Next returned io.EOF, or
// nil.
func (r *Reader) End() *End { return r.end }

// Next returns the next part of the bundle. The first part is always the
// manifest. After the last part, Next checks the end member and the end
// of the tar stream, and returns io.EOF. Other errors match ErrFormat,
// ErrLimit or ErrTruncated, or come from the underlying reader. After an
// error, each call returns the same error.
func (r *Reader) Next() (Part, error) {
	if r.err != nil {
		return Part{}, r.err
	}
	p, err := r.read()
	if err != nil {
		r.err = err
		return Part{}, err
	}
	return p, nil
}

// read reads the next part.
func (r *Reader) read() (Part, error) {
	hdr, err := r.tr.Next()
	if errors.Is(err, io.EOF) {
		if r.m == nil {
			return Part{}, fmt.Errorf("%w: the bundle has no manifest", ErrTruncated)
		}
		return Part{}, fmt.Errorf("%w: the bundle has no end member", ErrTruncated)
	}
	if err != nil {
		return Part{}, readError(err)
	}
	if r.m == nil {
		return r.manifest(hdr)
	}
	switch name := hdr.Name; {
	case name == EndName:
		return Part{}, r.endMember(hdr)
	case strings.HasPrefix(name, TemplatePrefix):
		return r.template(hdr)
	case strings.HasPrefix(name, RootfsPrefix):
		return r.rootfs(hdr)
	case strings.HasPrefix(name, DiskPrefix):
		return r.disk(hdr)
	case name == ManifestName:
		return Part{}, fmt.Errorf("%w: the bundle has two manifests", ErrFormat)
	default:
		return Part{}, fmt.Errorf("%w: the bundle has the member %s, which is not known", ErrFormat, quote(name))
	}
}

// readError converts an error of the tar reader. The text of an error of
// archive/tar can quote a name from the stream, so readError does not copy
// it.
func readError(err error) error {
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("%w: the stream ends in the middle of a member", ErrTruncated)
	case errors.Is(err, ErrTruncated), errors.Is(err, ErrFormat), errors.Is(err, ErrLimit):
		return err
	case errors.Is(err, tar.ErrHeader), strings.HasPrefix(err.Error(), "archive/tar:"):
		return fmt.Errorf("%w: the tar stream is not valid", ErrFormat)
	}
	return fmt.Errorf("move: read the bundle: %w", err)
}

// regular checks that hdr is a regular file.
func regular(hdr *tar.Header, what string) error {
	if hdr.Typeflag != tar.TypeReg {
		return fmt.Errorf("%w: %s is not a regular file", ErrFormat, what)
	}
	return nil
}

// manifest reads the first member.
func (r *Reader) manifest(hdr *tar.Header) (Part, error) {
	if hdr.Name != ManifestName {
		return Part{}, fmt.Errorf("%w: the first member is %s; it must be %s", ErrFormat, quote(hdr.Name), ManifestName)
	}
	if err := regular(hdr, "the manifest"); err != nil {
		return Part{}, err
	}
	if hdr.Size > r.lim.MaxManifest {
		return Part{}, fmt.Errorf("the manifest has more than %d bytes: %w", r.lim.MaxManifest, ErrLimit)
	}
	data, err := io.ReadAll(io.LimitReader(r.tr, hdr.Size))
	if err != nil {
		return Part{}, readError(err)
	}
	m, err := ParseManifest(data)
	if err != nil {
		return Part{}, err
	}
	r.m = m
	r.part = partManifest
	return Part{Kind: PartManifest, Manifest: m, Size: int64(len(data)), Data: bytes.NewReader(data)}, nil
}

// enter moves the Reader to the part p.
func (r *Reader) enter(p part, what string) error {
	switch {
	case p < r.part:
		return fmt.Errorf("%w: %s comes after the disk", ErrFormat, what)
	case p == partDisk && r.part == partRootfs, p == partRootfs && r.part == partDisk:
		return fmt.Errorf("%w: the bundle has both forms of the disk", ErrFormat)
	}
	r.part = p
	return nil
}

// template reads a file of the template layout.
func (r *Reader) template(hdr *tar.Header) (Part, error) {
	if err := r.enter(partTemplate, "a template file"); err != nil {
		return Part{}, err
	}
	name := strings.TrimPrefix(hdr.Name, TemplatePrefix)
	if err := layoutstage.CheckName(name); err != nil {
		return Part{}, fmt.Errorf("%w: the template member %s is not allowed", ErrFormat, quote(hdr.Name))
	}
	if err := regular(hdr, "the template file "+name); err != nil {
		return Part{}, err
	}
	if r.templateNames[name] {
		return Part{}, fmt.Errorf("%w: the bundle has the template file %s two times", ErrFormat, name)
	}
	if len(r.templateNames) >= r.lim.MaxTemplateFiles {
		return Part{}, fmt.Errorf("the template has more than %d files: %w", r.lim.MaxTemplateFiles, ErrLimit)
	}
	if max := templateLimit(name); max > 0 {
		if hdr.Size > max {
			return Part{}, fmt.Errorf("the template file %s has more than %d bytes: %w", name, max, ErrLimit)
		}
	} else {
		if hdr.Size > r.lim.MaxTemplateBytes-r.seen.TemplateBytes {
			return Part{}, fmt.Errorf("the template blobs have more than %d bytes: %w", r.lim.MaxTemplateBytes, ErrLimit)
		}
		if hdr.Size > r.m.TemplateBytes-r.seen.TemplateBytes {
			return Part{}, fmt.Errorf("the template blobs have more than the %d bytes of the manifest: %w", r.m.TemplateBytes, ErrLimit)
		}
		r.seen.TemplateBytes += hdr.Size
	}
	r.templateNames[name] = true
	r.seen.Entries++
	return Part{Kind: PartTemplate, Name: name, Size: hdr.Size, Data: dataReader{r.tr}}, nil
}

// rootfs reads an entry of the layer.
func (r *Reader) rootfs(hdr *tar.Header) (Part, error) {
	if !r.m.Disk.Has(DiskFormatLayer) {
		return Part{}, fmt.Errorf("%w: the bundle has layer entries, but the manifest does not have the disk form %s", ErrFormat, DiskFormatLayer)
	}
	if err := r.enter(partRootfs, "a layer entry"); err != nil {
		return Part{}, err
	}
	n := r.layerEntries + 1
	if n > r.lim.MaxLayerEntries {
		return Part{}, fmt.Errorf("the layer has more than %d entries: %w", r.lim.MaxLayerEntries, ErrLimit)
	}
	out := *hdr
	out.Name = strings.TrimPrefix(hdr.Name, RootfsPrefix)
	if err := layerEntry(&out); err != nil {
		return Part{}, fmt.Errorf("%w: the layer entry number %d %v", ErrFormat, n, err)
	}
	if out.Typeflag == tar.TypeReg {
		if out.Size > r.lim.MaxLayerBytes-r.seen.LayerBytes {
			return Part{}, fmt.Errorf("the layer has more than %d bytes: %w", r.lim.MaxLayerBytes, ErrLimit)
		}
		r.seen.LayerBytes += out.Size
	}
	out.PAXRecords = maps.Clone(hdr.PAXRecords)
	// The record "path" has the name with the prefix.
	delete(out.PAXRecords, "path")
	out.Format = tar.FormatPAX
	r.layerEntries = n
	r.seen.Entries++
	return Part{Kind: PartRootfs, Name: out.Name, Header: &out, Size: out.Size, Data: dataReader{r.tr}}, nil
}

// disk reads an extent of the disk image.
func (r *Reader) disk(hdr *tar.Header) (Part, error) {
	d := r.m.Disk
	if !d.Has(DiskFormatImage) {
		return Part{}, fmt.Errorf("%w: the bundle has disk extents, but the manifest does not have the disk form %s", ErrFormat, DiskFormatImage)
	}
	if err := r.enter(partDisk, "a disk extent"); err != nil {
		return Part{}, err
	}
	if d.ImageBytes > r.lim.MaxDiskBytes {
		return Part{}, fmt.Errorf("the disk image has more than %d bytes: %w", r.lim.MaxDiskBytes, ErrLimit)
	}
	off, err := parseExtentName(strings.TrimPrefix(hdr.Name, DiskPrefix))
	if err != nil {
		return Part{}, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	if err := regular(hdr, "a disk extent"); err != nil {
		return Part{}, err
	}
	if err := checkExtent(off, hdr.Size, r.next, d.ImageBytes); err != nil {
		return Part{}, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	r.next = off + hdr.Size
	r.seen.DiskBytes += hdr.Size
	r.seen.Entries++
	return Part{Kind: PartDisk, Offset: off, Size: hdr.Size, Data: dataReader{r.tr}}, nil
}

// endMember reads the end member, compares its counts with the stream and
// checks that the tar stream ends after it. It returns io.EOF when all is
// correct.
func (r *Reader) endMember(hdr *tar.Header) error {
	if err := regular(hdr, "the end member"); err != nil {
		return err
	}
	if hdr.Size > maxEnd {
		return fmt.Errorf("the end member has more than %d bytes: %w", maxEnd, ErrLimit)
	}
	data, err := io.ReadAll(io.LimitReader(r.tr, hdr.Size))
	if err != nil {
		return readError(err)
	}
	var e End
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return fmt.Errorf("%w: the end member is not valid: %s", ErrFormat, jsonProblem(err))
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: the end member has data after its JSON value", ErrFormat)
	}
	if err := r.endForm(&e); err != nil {
		return err
	}
	counts := e
	counts.DiskFormat = ""
	if counts != r.seen {
		return fmt.Errorf("%w: the end member counts %d members, but the stream has %d, or the bytes are not the same",
			ErrTruncated, e.Entries, r.seen.Entries)
	}
	if _, err := r.tr.Next(); err == nil {
		return fmt.Errorf("%w: the bundle has a member after the end member", ErrFormat)
	} else if !errors.Is(err, io.EOF) {
		return readError(err)
	}
	r.end = &e
	r.part = partEnd
	return io.EOF
}

// endForm checks the disk form of the end member e against the members
// and the manifest, and fills it from the members when e does not have it.
func (r *Reader) endForm(e *End) error {
	var got string
	switch r.part {
	case partRootfs:
		got = DiskFormatLayer
	case partDisk:
		got = DiskFormatImage
	}
	switch {
	case e.DiskFormat == "":
		e.DiskFormat = got
		return nil
	case e.DiskFormat != DiskFormatLayer && e.DiskFormat != DiskFormatImage:
		return fmt.Errorf("%w: the end member has the disk form %s, which is not known", ErrFormat, quote(e.DiskFormat))
	case got != "" && e.DiskFormat != got:
		return fmt.Errorf("%w: the end member has the disk form %s, but the bundle has the disk form %s", ErrFormat, e.DiskFormat, got)
	case !r.m.Disk.Has(e.DiskFormat):
		return fmt.Errorf("%w: the end member has the disk form %s, but the manifest does not have it", ErrFormat, e.DiskFormat)
	case e.DiskFormat == DiskFormatImage && r.m.Disk.ImageBytes > r.lim.MaxDiskBytes:
		return fmt.Errorf("the disk image has more than %d bytes: %w", r.lim.MaxDiskBytes, ErrLimit)
	}
	return nil
}

// dataReader reads the data of a member and converts the errors of the
// tar reader.
type dataReader struct{ r io.Reader }

func (d dataReader) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = readError(err)
	}
	return n, err
}
