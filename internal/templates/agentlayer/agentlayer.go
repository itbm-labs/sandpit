// Package agentlayer makes the image layer of an official agent template on
// the host. It downloads the pinned files of the vendor of the agent, and
// writes one tar stream with them, the configuration files and the links of
// the template (officialtemplates.Layer). It runs no program of the vendor
// and needs no Docker and no sandbox.
//
// The package does not trust a download:
//
//   - It connects only to the hosts of the Layer, with https, also after a
//     redirect.
//   - It checks the pinned checksum of the complete file while it reads.
//     Write returns an error when the checksum is wrong, so the caller must
//     not use the stream before Write returns nil.
//   - It limits the size of the download, the size of the unpacked files and
//     the number of entries.
//   - An archive can have only files and folders. A link, a device, an
//     absolute path, a ".." element, a whiteout name or a control character
//     in a name is an error. Each file goes below the folder of its
//     download.
//
// The same Layer always gives the same bytes: the owner, the modes and the
// times in the stream do not come from the archive or from the clock.
package agentlayer

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/klauspost/compress/gzip"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

const (
	// maxDownload is the largest size of one download.
	maxDownload int64 = 2 << 30
	// maxUnpacked is the largest sum of the sizes of the files of a layer.
	maxUnpacked int64 = 8 << 30
	// maxEntries is the largest number of entries of the archives of a
	// layer.
	maxEntries = 200_000
	// maxName is the largest length of the name of an entry.
	maxName = 1024
)

// modTime is the time of each entry. npm gives this time to the files of
// each package.
var modTime = time.Date(1985, time.October, 26, 8, 15, 0, 0, time.UTC)

// baseDirs are folders that each base image has. The layer does not have
// them, so that it does not change their mode. The unpacker makes a missing
// parent folder with root as the owner and mode 0755.
var baseDirs = map[string]bool{
	"etc": true, "usr": true, "usr/local": true, "usr/local/bin": true, "usr/local/lib": true,
	"usr/local/lib/node_modules": true, "usr/local/share": true, "usr/local/share/doc": true,
}

// Maker makes layers. The zero value is not ready: use New.
type Maker struct {
	transport http.RoundTripper
	// idle is the time after which a connection with no data stops.
	idle time.Duration
	// sleep waits between two attempts of a download.
	sleep func(context.Context, time.Duration) error

	maxDownload, maxUnpacked int64
	maxEntries               int
}

// New returns a Maker that sends its requests with rt. With rt nil, it uses
// the proxy of the environment (HTTPS_PROXY and NO_PROXY), as an image pull
// does.
func New(rt http.RoundTripper) *Maker {
	if rt == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.ResponseHeaderTimeout = idleTimeout
		rt = t
	}
	return &Maker{
		transport: rt, idle: idleTimeout, sleep: sleep,
		maxDownload: maxDownload, maxUnpacked: maxUnpacked, maxEntries: maxEntries,
	}
}

// Write downloads the files of the layer l, and writes the layer to w as an
// uncompressed tar stream. progress gets short status lines; it can be nil.
// The stream is complete and checked only when Write returns nil. An error
// of a download is an *Error.
func (m *Maker) Write(ctx context.Context, l *officialtemplates.Layer, w io.Writer, progress func(string)) error {
	if progress == nil {
		progress = func(string) {}
	}
	lw := newLayerWriter(w, m.maxUnpacked, m.maxEntries)
	for i := range l.Downloads {
		if err := m.download(ctx, &l.Downloads[i], lw, progress); err != nil {
			return err
		}
	}
	for _, f := range l.Files {
		p, err := rel(f.Path)
		if err != nil {
			return err
		}
		if err := lw.file(p, f.Mode, int64(len(f.Data)), bytes.NewReader(f.Data)); err != nil {
			return err
		}
	}
	for _, k := range l.Links {
		if err := lw.link(k); err != nil {
			return err
		}
	}
	return lw.tw.Close()
}

// download writes the files of one download into the layer.
func (m *Maker) download(ctx context.Context, d *officialtemplates.Download, lw *layerWriter, progress func(string)) error {
	f, err := m.open(ctx, d, progress)
	if err != nil {
		return err
	}
	defer f.Close()
	switch d.Format {
	case officialtemplates.FormatFile:
		err = m.single(d, f, lw)
	case officialtemplates.FormatTarGzip, officialtemplates.FormatFlatTarGzip:
		err = lw.archive(d, f)
	default:
		return fmt.Errorf("agentlayer: %s: unknown format %q", d.Name, d.Format)
	}
	if lw.out.err != nil {
		return lw.out.err
	}
	// Read the rest, also after an error of the content: a wrong checksum
	// tells more than, for example, a bad gzip header.
	if cerr := f.finish(ctx); cerr != nil {
		return cerr
	}
	var content *contentError
	if errors.As(err, &content) {
		return f.fail(ReasonContent, content.err)
	}
	return err
}

// single writes the download of one file. The tar header needs the size
// before the data, so the server must send it.
func (m *Maker) single(d *officialtemplates.Download, f *file, lw *layerWriter) error {
	if len(d.Pick) != 1 {
		return fmt.Errorf("agentlayer: %s has no target", d.Name)
	}
	if f.size < 0 {
		return f.fail(ReasonNetwork, errors.New("the server did not send the size of the file"))
	}
	p, err := rel(d.Pick[0].Target)
	if err != nil {
		return err
	}
	return lw.file(p, d.Pick[0].Mode, f.size, f)
}

// contentError is an error of the content of an archive.
type contentError struct{ err error }

func (e *contentError) Error() string { return e.err.Error() }

func contentf(format string, args ...any) error {
	return &contentError{fmt.Errorf(format, args...)}
}

// output keeps the error of the target of the layer, so that readError can
// tell it from an error of an archive.
type output struct {
	w   io.Writer
	err error
}

func (o *output) Write(p []byte) (int, error) {
	n, err := o.w.Write(p)
	if err != nil {
		o.err = err
	}
	return n, err
}

// layerWriter writes the entries of a layer.
type layerWriter struct {
	out *output
	tw  *tar.Writer
	// nodes are the paths of the layer: a folder has fs.ModeDir.
	nodes map[string]fs.FileMode
	// left and entries are the bytes and the entries that the layer can
	// still have.
	left    int64
	entries int
}

func newLayerWriter(w io.Writer, left int64, entries int) *layerWriter {
	out := &output{w: w}
	return &layerWriter{out: out, tw: tar.NewWriter(out), nodes: map[string]fs.FileMode{}, left: left, entries: entries}
}

// rel returns the name in the tar stream of an absolute and clean path.
func rel(p string) (string, error) {
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
		return "", fmt.Errorf("agentlayer: the path %q is not valid", p)
	}
	return p[1:], nil
}

// dir adds the folder p and its parents.
func (w *layerWriter) dir(p string) error {
	if p == "." || baseDirs[p] {
		return nil
	}
	if mode, ok := w.nodes[p]; ok {
		if !mode.IsDir() {
			return contentf("%s is a file and a folder", p)
		}
		return nil
	}
	if err := w.dir(path.Dir(p)); err != nil {
		return err
	}
	w.nodes[p] = fs.ModeDir
	return w.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: p + "/", Mode: 0o755, ModTime: modTime})
}

// add records a new file or link at p.
func (w *layerWriter) add(p string) error {
	if _, dup := w.nodes[p]; dup || baseDirs[p] {
		return contentf("%s occurs two times", p)
	}
	if err := w.dir(path.Dir(p)); err != nil {
		return err
	}
	w.nodes[p] = 0
	return nil
}

func (w *layerWriter) file(p string, mode, size int64, r io.Reader) error {
	if size > w.left {
		return contentf("the files are too large")
	}
	w.left -= size
	if err := w.add(p); err != nil {
		return err
	}
	if err := w.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: p, Size: size, Mode: mode & 0o777, ModTime: modTime}); err != nil {
		return err
	}
	n, err := io.CopyBuffer(struct{ io.Writer }{w.tw}, io.LimitReader(r, size), make([]byte, 256<<10))
	if err != nil {
		return err
	}
	if n != size {
		return contentf("%s has %d bytes, want %d", p, n, size)
	}
	return nil
}

func (w *layerWriter) link(k officialtemplates.Link) error {
	p, err := rel(k.Path)
	if err != nil {
		return err
	}
	if err := w.add(p); err != nil {
		return err
	}
	h := &tar.Header{Typeflag: tar.TypeSymlink, Name: p, Linkname: k.Target, Mode: 0o777, ModTime: modTime}
	if k.Hard {
		target, err := rel(k.Target)
		if err != nil {
			return err
		}
		if mode, ok := w.nodes[target]; !ok || mode.IsDir() || target == p {
			return fmt.Errorf("agentlayer: the hard link %s has no file %s", k.Path, k.Target)
		}
		h.Typeflag, h.Linkname, h.Mode = tar.TypeLink, target, 0o755
	}
	return w.tw.WriteHeader(h)
}

// archive writes the files of the archive r that d selects.
func (w *layerWriter) archive(d *officialtemplates.Download, r io.Reader) error {
	dir := ""
	if len(d.Pick) == 0 {
		var err error
		if dir, err = rel(d.Dir); err != nil {
			return err
		}
	}
	zr, err := gzip.NewReader(bufio.NewReaderSize(r, 256<<10))
	if err != nil {
		return w.readError(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	top := ""
	sizes := map[string]int64{}
	// sums are the checksums of the files, for Download.Repeats.
	sums := map[string][sha256.Size]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return w.readError(err)
		}
		if w.entries--; w.entries < 0 {
			return contentf("the archive has too many entries")
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if d.Repeats {
			h.Name = strings.ReplaceAll(h.Name, "/./", "/")
		}
		first, name, err := entryName(h)
		if err != nil {
			return err
		}
		if d.Format == officialtemplates.FormatFlatTarGzip {
			first, name = "", path.Join(first, name)
		}
		if top == "" {
			top = first
		}
		if first != top {
			return contentf("the archive has the top folders %q and %q", top, first)
		}
		if h.Typeflag == tar.TypeDir {
			// The layer has the parent folders of its files, as npm does.
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return contentf("%q is not a file or a folder (type %q)", name, h.Typeflag)
		}
		if name == "" {
			return contentf("the file %q is not in a top folder", first)
		}
		if _, dup := sizes[name]; dup {
			if !d.Repeats || sizes[name] != h.Size {
				return contentf("%q occurs two times", name)
			}
			again := sha256.New()
			if _, err := io.Copy(again, tr); err != nil {
				return w.readError(err)
			}
			if [sha256.Size]byte(again.Sum(nil)) != sums[name] {
				return contentf("%q occurs two times with another content", name)
			}
			continue
		}
		sizes[name] = h.Size
		if h.Size < 0 || h.Size > w.left {
			return contentf("the files of the archive are too large")
		}
		target, mode, ok, err := place(d, dir, name, h.Mode)
		if err != nil {
			return err
		}
		if !ok {
			w.left -= h.Size
			continue
		}
		var data io.Reader = tr
		sum := sha256.New()
		if d.Repeats {
			data = io.TeeReader(tr, sum)
		}
		if err := w.file(target, mode, h.Size, data); err != nil {
			return w.readError(err)
		}
		if d.Repeats {
			sums[name] = [sha256.Size]byte(sum.Sum(nil))
		}
	}
	// The end of the tar stream is not the end of the gzip stream: read the
	// rest, so that the gzip checksum is checked.
	if n, err := io.Copy(io.Discard, io.LimitReader(zr, w.left+1)); err != nil {
		return w.readError(err)
	} else if n > w.left {
		return contentf("the files of the archive are too large")
	}
	need := slices.Clone(d.Need)
	for _, p := range d.Pick {
		need = append(need, p.Name)
	}
	for _, n := range need {
		if sizes[n] == 0 {
			return contentf("the archive has no file %q, or the file is empty", n)
		}
	}
	return nil
}

// place returns the path and the mode in the layer of the entry name of the
// download d. ok is false when the layer does not have the entry.
func place(d *officialtemplates.Download, dir, name string, mode int64) (target string, m int64, ok bool, err error) {
	if len(d.Pick) > 0 {
		for _, p := range d.Pick {
			if p.Name == name {
				t, err := rel(p.Target)
				return t, p.Mode, true, err
			}
		}
		return "", 0, false, nil
	}
	if slices.Contains(d.Skip, name) {
		return "", 0, false, nil
	}
	// npm unpacks a file with these modes (umask 022).
	m = (mode | 0o666) &^ 0o022 & 0o777
	if slices.Contains(d.Exec, name) {
		m = 0o755
	}
	return path.Join(dir, name), m, true, nil
}

// entryName checks the name of an entry. It returns the top folder and the
// rest of the name.
func entryName(h *tar.Header) (top, name string, err error) {
	n := h.Name
	if h.Typeflag == tar.TypeDir {
		n = strings.TrimSuffix(n, "/")
	}
	bad := len(n) > maxName || !utf8.ValidString(n) || !fs.ValidPath(n) || n == "." || strings.Contains(n, `\`) ||
		strings.ContainsFunc(n, unicode.IsControl)
	for _, e := range strings.Split(n, "/") {
		// A whiteout name removes a file of the base image.
		bad = bad || len(e) > 255 || strings.HasPrefix(e, ".wh.")
	}
	if bad {
		if len(n) > 128 {
			n = n[:128] + "..."
		}
		return "", "", contentf("the name %q is not valid", n)
	}
	top, name, _ = strings.Cut(n, "/")
	return top, name, nil
}

// readError returns an error of the read of an archive as an error of its
// content, unless it is an error of the download or of the layer.
func (w *layerWriter) readError(err error) error {
	var e *Error
	var c *contentError
	if w.out.err != nil || errors.As(err, &e) || errors.As(err, &c) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &contentError{err}
}
