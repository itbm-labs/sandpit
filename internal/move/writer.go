package move

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
)

// The parts of a bundle, in their order.
type part int

const (
	partNone part = iota
	partManifest
	partTemplate
	partRootfs
	partDisk
	partEnd
)

// memberTime is the modification time of the members that the Writer
// makes: the manifest, the template files, the extents and the end member.
var memberTime = time.Unix(0, 0).UTC()

// Writer writes a move bundle. Call Manifest first, then TemplateFile for
// each template file, then RootfsEntry or DiskExtent for the disk, and
// then Close. The Writer checks the same rules as the Reader, so that a
// Reader with DefaultLimits accepts each bundle that the Writer makes.
// After an error, the bundle is not valid and each call returns the same
// error. A Writer is not safe for concurrent use.
type Writer struct {
	tw   *tar.Writer
	part part
	disk Disk
	// templateBytes is Manifest.TemplateBytes.
	templateBytes int64
	names         map[string]bool
	layerEntries  int64
	next          int64
	end           End
	err           error
}

// NewWriter returns a Writer that writes a bundle to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{tw: tar.NewWriter(w), names: map[string]bool{}}
}

// fail keeps the first error and returns it.
func (w *Writer) fail(err error) error {
	if w.err == nil {
		w.err = err
	}
	return w.err
}

// enter moves the Writer to the part p. Parts come in rising order, and a
// bundle has only one form of the disk.
func (w *Writer) enter(p part) error {
	if w.err != nil {
		return w.err
	}
	switch {
	case w.part == partEnd:
		return w.fail(errors.New("move: the writer is closed"))
	case w.part == partNone && p != partManifest:
		return w.fail(errors.New("move: write the manifest first"))
	case p < w.part, p == partManifest && w.part == partManifest:
		return w.fail(errors.New("move: the bundle parts are not in order"))
	case p == partDisk && w.part == partRootfs, p == partRootfs && w.part == partDisk:
		return w.fail(errors.New("move: a bundle has only one form of the disk"))
	}
	w.part = p
	return nil
}

// Manifest checks m and writes it as the first member.
func (w *Writer) Manifest(m *Manifest) error {
	if err := w.enter(partManifest); err != nil {
		return err
	}
	data, err := EncodeManifest(m)
	if err != nil {
		return w.fail(err)
	}
	w.disk = Disk{Formats: append([]string(nil), m.Disk.Formats...), LayerBytes: m.Disk.LayerBytes, ImageBytes: m.Disk.ImageBytes}
	w.templateBytes = m.TemplateBytes
	return w.member(ManifestName, data)
}

// member writes a regular file with the content data.
func (w *Writer) member(name string, data []byte) error {
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: memberTime}
	if err := w.tw.WriteHeader(hdr); err != nil {
		return w.fail(fmt.Errorf("move: write %s: %w", name, err))
	}
	if _, err := w.tw.Write(data); err != nil {
		return w.fail(fmt.Errorf("move: write %s: %w", name, err))
	}
	return nil
}

// copyData copies exactly size bytes from r into the current member.
func (w *Writer) copyData(what string, size int64, r io.Reader) error {
	n, err := io.Copy(w.tw, io.LimitReader(r, size))
	if err == nil && n != size {
		err = fmt.Errorf("the data ends after %d of %d bytes", n, size)
	}
	if err != nil {
		return w.fail(fmt.Errorf("move: write %s: %w", what, err))
	}
	return nil
}

// TemplateFile writes a file of the template layout: name is
// layoutstage.LayoutFile, layoutstage.IndexFile or a blob
// ("blobs/sha256/<hex>"). It copies exactly size bytes from r. The blobs
// together can have at most Manifest.TemplateBytes.
func (w *Writer) TemplateFile(name string, size int64, r io.Reader) error {
	if err := w.enter(partTemplate); err != nil {
		return err
	}
	if err := layoutstage.CheckName(name); err != nil {
		return w.fail(fmt.Errorf("move: %w", err))
	}
	if w.names[name] {
		return w.fail(fmt.Errorf("move: the template file %s is already in the bundle", name))
	}
	if len(w.names) >= layoutstage.DefaultMaxFiles {
		return w.fail(fmt.Errorf("move: the template has more than %d files: %w", layoutstage.DefaultMaxFiles, ErrLimit))
	}
	if size < 0 {
		return w.fail(fmt.Errorf("move: the template file %s has a negative size", name))
	}
	if max := templateLimit(name); max > 0 {
		if size > max {
			return w.fail(fmt.Errorf("move: the template file %s has more than %d bytes: %w", name, max, ErrLimit))
		}
	} else {
		if size > layoutstage.DefaultMaxBytes-w.end.TemplateBytes {
			return w.fail(fmt.Errorf("move: the template blobs have more than %d bytes: %w", layoutstage.DefaultMaxBytes, ErrLimit))
		}
		if size > w.templateBytes-w.end.TemplateBytes {
			return w.fail(fmt.Errorf("move: the template blobs have more than the %d bytes of the manifest: %w", w.templateBytes, ErrLimit))
		}
		w.end.TemplateBytes += size
	}
	w.names[name] = true
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: TemplatePrefix + name, Mode: 0o644, Size: size, ModTime: memberTime}
	if err := w.tw.WriteHeader(hdr); err != nil {
		return w.fail(fmt.Errorf("move: write the template file %s: %w", name, err))
	}
	w.end.Entries++
	return w.copyData("the template file "+name, size, r)
}

// RootfsEntry writes an entry of the layer with its header and, for a
// regular file, exactly hdr.Size bytes from r. The manifest must have the
// disk form DiskFormatLayer. The name in hdr is relative to the top folder
// of the layer. The Writer does not write the top folder itself ("." or
// "./"), but it records the disk form in the end member. So, to write a
// layer with no entries, give only the top folder. The Writer keeps the
// PAX records, the extended attributes, the owner, the mode and the times
// of the entry.
func (w *Writer) RootfsEntry(hdr *tar.Header, r io.Reader) error {
	if err := w.enter(partRootfs); err != nil {
		return err
	}
	if !w.disk.Has(DiskFormatLayer) {
		return w.fail(fmt.Errorf("move: the manifest does not have the disk form %s", DiskFormatLayer))
	}
	if hdr.Typeflag == tar.TypeDir && (hdr.Name == "." || hdr.Name == "./") {
		return nil
	}
	n := w.layerEntries + 1
	if n > savelayer.DefaultMaxEntries {
		return w.fail(fmt.Errorf("move: the layer has more than %d entries: %w", savelayer.DefaultMaxEntries, ErrLimit))
	}
	if err := layerEntry(hdr); err != nil {
		return w.fail(fmt.Errorf("%w: the layer entry number %d %v", ErrFormat, n, err))
	}
	if hdr.Typeflag == tar.TypeReg && hdr.Size > savelayer.DefaultMaxBytes-w.end.LayerBytes {
		return w.fail(fmt.Errorf("move: the layer has more than %d bytes: %w", savelayer.DefaultMaxBytes, ErrLimit))
	}
	out := *hdr
	out.Name = RootfsPrefix + hdr.Name
	out.PAXRecords = maps.Clone(hdr.PAXRecords)
	// The record "path" has the old name. The tar writer ignores it, but
	// it is clearer to remove it.
	delete(out.PAXRecords, "path")
	out.Format = tar.FormatPAX
	if err := w.tw.WriteHeader(&out); err != nil {
		if strings.HasPrefix(err.Error(), "archive/tar:") {
			// The text can quote the name, which comes from the guest.
			return w.fail(fmt.Errorf("%w: the tar writer cannot write the layer entry number %d", ErrFormat, n))
		}
		return w.fail(fmt.Errorf("move: write the layer entry number %d: %w", n, err))
	}
	w.end.Entries++
	w.layerEntries++
	if hdr.Typeflag != tar.TypeReg {
		return nil
	}
	w.end.LayerBytes += hdr.Size
	return w.copyData(fmt.Sprintf("the layer entry number %d", n), hdr.Size, r)
}

// DiskExtent writes the extent of the disk image at off with exactly size
// bytes from r. The manifest must have the disk form DiskFormatImage. The
// offset and the size must be multiples of ExtentAlign, the extent must
// start at or after the end of the extent before it, and it must end
// inside the image (Disk.ImageBytes).
func (w *Writer) DiskExtent(off, size int64, r io.Reader) error {
	if err := w.enter(partDisk); err != nil {
		return err
	}
	if !w.disk.Has(DiskFormatImage) {
		return w.fail(fmt.Errorf("move: the manifest does not have the disk form %s", DiskFormatImage))
	}
	if err := checkExtent(off, size, w.next, w.disk.ImageBytes); err != nil {
		return w.fail(fmt.Errorf("%w: %v", ErrFormat, err))
	}
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: extentName(off), Mode: 0o600, Size: size, ModTime: memberTime}
	if err := w.tw.WriteHeader(hdr); err != nil {
		return w.fail(fmt.Errorf("move: write the disk extent at %d: %w", off, err))
	}
	w.next = off + size
	w.end.Entries++
	w.end.DiskBytes += size
	return w.copyData(fmt.Sprintf("the disk extent at %d", off), size, r)
}

// DiskFile writes the extents of the disk image f that can hold data (see
// Extents). The manifest must have the disk form DiskFormatImage, and the
// length of f must be Disk.ImageBytes of the manifest. The Writer records
// the disk form in the end member, also when f has no data. The file must
// not change while DiskFile reads it: export only a stopped sandbox.
func (w *Writer) DiskFile(f *os.File) error {
	if err := w.enter(partDisk); err != nil {
		return err
	}
	if !w.disk.Has(DiskFormatImage) {
		return w.fail(fmt.Errorf("move: the manifest does not have the disk form %s", DiskFormatImage))
	}
	fi, err := f.Stat()
	if err != nil {
		return w.fail(fmt.Errorf("move: read the disk image: %w", err))
	}
	if fi.Size() != w.disk.ImageBytes {
		return w.fail(fmt.Errorf("move: the disk image has %d bytes, but the manifest tells %d", fi.Size(), w.disk.ImageBytes))
	}
	err = Extents(f, func(e Extent) error {
		return w.DiskExtent(e.Offset, e.Size, io.NewSectionReader(f, e.Offset, e.Size))
	})
	if err != nil {
		return w.fail(err)
	}
	return nil
}

// Close writes the end member and the end of the tar stream. It does not
// close the underlying writer.
func (w *Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if w.part == partEnd {
		return nil
	}
	if w.part == partNone {
		return w.fail(errors.New("move: the bundle has no manifest"))
	}
	switch w.part {
	case partRootfs:
		w.end.DiskFormat = DiskFormatLayer
	case partDisk:
		w.end.DiskFormat = DiskFormatImage
	}
	data, err := json.Marshal(w.end)
	if err != nil {
		return w.fail(err)
	}
	if err := w.member(EndName, data); err != nil {
		return err
	}
	w.part = partEnd
	if err := w.tw.Close(); err != nil {
		return w.fail(fmt.Errorf("move: close the tar stream: %w", err))
	}
	return nil
}
