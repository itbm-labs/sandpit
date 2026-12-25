package unpack

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
)

const (
	// maxNameLen is the longest entry name or link target (PATH_MAX).
	maxNameLen = 4096
	// maxEntries limits the number of tar entries of one call.
	maxEntries = 10_000_000
	// zstdMaxWindow limits the zstd window (memory) size: 128 MiB, the
	// largest window of "zstd --long".
	zstdMaxWindow = 1 << 27
	// zstdBigWindow is the largest window of a layer that is decompressed
	// ahead: "zstd -19" uses 8 MiB. With a larger one, several decoders at
	// the same time would need too much memory.
	zstdBigWindow = 16 << 20

	whiteoutPrefix = ".wh."
	whiteoutMeta   = ".wh..wh."
	whiteoutOpaque = ".wh..wh..opq"
)

var (
	magicGzip = []byte{0x1f, 0x8b}
	magicZstd = []byte{0x28, 0xb5, 0x2f, 0xfd}
)

// errTooLarge is returned when the layers are larger than the limit.
var errTooLarge = errors.New("layer contents are larger than the size limit")

func extractFolders(ctx context.Context, folders []Folder, opts Options, target func(i int) (string, func() error, error)) error {
	var blobs []string
	for _, f := range folders {
		blobs = append(blobs, f.Layers...)
	}
	ahead := NewReadAhead(ctx, len(blobs), 0, func(i int) (io.ReadCloser, error) { return os.Open(blobs[i]) })
	defer ahead.Close()
	x := newExtractor(ctx, opts)
	done := 0
	extract := func(f Folder, dir string) error {
		if err := x.open(dir); err != nil {
			return err
		}
		defer x.close()
		for range f.Layers {
			done++
			if err := x.nextLayer(ahead); err != nil {
				return fmt.Errorf("unpack layer %d of %d: %w", done, len(blobs), err)
			}
		}
		return nil
	}
	for i, f := range folders {
		if len(f.Layers) == 0 && target != nil {
			continue
		}
		dir, finish := f.Dir, func() error { return nil }
		if target != nil {
			var err error
			if dir, finish, err = target(i); err != nil {
				return err
			}
		}
		err := extract(f, dir)
		if ferr := finish(); err == nil {
			err = ferr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func extractTar(ctx context.Context, r io.Reader, dst string, opts Options) error {
	x := newExtractor(ctx, opts)
	if err := x.open(dst); err != nil {
		return err
	}
	defer x.close()
	return x.layer(r)
}

// extractor holds the state of one extraction. It writes to one folder at
// a time (open, close), and its limits apply to all the folders together.
type extractor struct {
	ctx  context.Context
	root *os.Root
	opts Options
	max  int64

	written int64
	entries int64
	buf     []byte

	// dirs are relative paths that are known to be real folders. Each
	// removal clears it.
	dirs map[string]struct{}
	// seen are the paths of the current layer: each entry and its parent
	// folders. Whiteouts do not remove them.
	seen map[string]struct{}
	// dirMeta is the folder metadata of the current layer. It is applied at
	// the end of the layer, so that later entries do not change the
	// modification times and a read-only folder can still get entries.
	dirMeta []dirMeta
}

type dirMeta struct {
	name         string
	mode         fs.FileMode
	atime, mtime time.Time
}

func newExtractor(ctx context.Context, opts Options) *extractor {
	limit := opts.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxBytes
	}
	return &extractor{ctx: ctx, opts: opts, max: limit, buf: make([]byte, 256<<10)}
}

// open sets the folder that the extractor writes to. It makes the folder
// when it does not exist.
func (x *extractor) open(dst string) error {
	if dst == "" {
		return errors.New("unpack: empty target folder")
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return fmt.Errorf("unpack: make target folder: %w", err)
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return fmt.Errorf("unpack: open target folder: %w", err)
	}
	x.root = root
	x.dirs = map[string]struct{}{".": {}}
	return nil
}

func (x *extractor) close() { x.root.Close() }

// nextLayer extracts the next layer of ahead.
func (x *extractor) nextLayer(ahead *ReadAhead) error {
	r, err := ahead.Next()
	if err != nil {
		return err
	}
	if err := x.layer(r); err != nil {
		return err
	}
	// Read the rest of the stream, so that the gzip checksum is checked.
	// The bytes count against the size limit.
	return x.drain(r)
}

// Decompress returns a reader of the tar stream in r, which is a tar, a
// gzip tar or a zstd tar. Call the function that it returns after the read.
// The reader has no size limit: the caller must limit the bytes that it
// reads.
func Decompress(r io.Reader) (io.Reader, func(), error) {
	return decompress(r, func() error { return nil })
}

// decompress is Decompress. It calls bigWindow before it makes a decoder
// that needs much memory.
func decompress(r io.Reader, bigWindow func() error) (io.Reader, func(), error) {
	br := bufio.NewReaderSize(r, 1<<20)
	magic, err := br.Peek(4)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("read layer: %w", err)
	}
	switch {
	case bytes.HasPrefix(magic, magicGzip):
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, fmt.Errorf("read gzip layer: %w", err)
		}
		return zr, func() { zr.Close() }, nil
	case bytes.HasPrefix(magic, magicZstd):
		var h zstd.Header
		head, _ := br.Peek(zstd.HeaderMaxSize)
		if h.Decode(head) == nil && h.WindowSize > zstdBigWindow {
			if err := bigWindow(); err != nil {
				return nil, nil, err
			}
		}
		zr, err := zstd.NewReader(br,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxWindow(zstdMaxWindow))
		if err != nil {
			return nil, nil, fmt.Errorf("read zstd layer: %w", err)
		}
		return zr, zr.Close, nil
	default:
		return br, func() {}, nil
	}
}

func (x *extractor) drain(r io.Reader) error {
	for {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		n, err := r.Read(x.buf)
		x.written += int64(n)
		if x.written > x.max {
			return errTooLarge
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read layer: %w", err)
		}
	}
}

// layer extracts one uncompressed tar stream.
func (x *extractor) layer(r io.Reader) error {
	x.seen = map[string]struct{}{}
	x.dirMeta = x.dirMeta[:0]
	tr := tar.NewReader(r)
	for {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar: %w", err)
		}
		x.entries++
		if x.entries > maxEntries {
			return fmt.Errorf("layer has more than %d entries", maxEntries)
		}
		if err := x.entry(tr, hdr); err != nil {
			return fmt.Errorf("entry %q: %w", hdr.Name, err)
		}
	}
	return x.finishLayer()
}

// cleanName returns the clean relative path of a tar entry name, or "."
// for the root folder.
func cleanName(name string) (string, error) {
	if name == "" {
		return "", errors.New("empty name")
	}
	if len(name) > maxNameLen {
		return "", errors.New("name is too long")
	}
	if strings.IndexByte(name, 0) >= 0 {
		return "", errors.New("name contains a NUL byte")
	}
	n := strings.TrimLeft(name, "/")
	for _, elem := range strings.Split(n, "/") {
		if elem == ".." {
			return "", errors.New(`name contains a ".." element`)
		}
	}
	n = path.Clean(n)
	if n == "" || n == "/" {
		n = "."
	}
	return n, nil
}

func (x *extractor) entry(tr *tar.Reader, hdr *tar.Header) error {
	switch hdr.Typeflag {
	case tar.TypeXGlobalHeader, tar.TypeXHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
		return nil
	}
	name, err := cleanName(hdr.Name)
	if err != nil {
		return err
	}
	dir, base := path.Split(name)
	dir = path.Clean(dir)
	if dir == "" {
		dir = "."
	}

	if strings.HasPrefix(base, whiteoutPrefix) {
		return x.whiteout(dir, base)
	}
	if name == "." {
		if hdr.Typeflag == tar.TypeDir {
			// The root folder belongs to the caller.
			return nil
		}
		return errors.New("entry replaces the root folder")
	}
	if err := x.ensureDir(dir); err != nil {
		return err
	}
	x.markSeen(name)

	switch hdr.Typeflag {
	case tar.TypeDir:
		return x.mkdir(name, hdr)
	case tar.TypeReg, tar.TypeGNUSparse:
		return x.file(name, hdr, tr)
	case tar.TypeSymlink:
		return x.symlink(name, hdr)
	case tar.TypeLink:
		return x.hardlink(name, hdr)
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return x.device(dir, base, name, hdr)
	default:
		return fmt.Errorf("unsupported entry type %q", hdr.Typeflag)
	}
}

// markSeen records name and its parent folders as part of the current
// layer.
func (x *extractor) markSeen(name string) {
	for name != "." {
		if _, ok := x.seen[name]; ok {
			return
		}
		x.seen[name] = struct{}{}
		name = path.Dir(name)
	}
}

// whiteout applies a whiteout entry in folder dir.
func (x *extractor) whiteout(dir, base string) error {
	if base == whiteoutOpaque {
		ok, err := x.isDir(dir)
		if err != nil || !ok {
			return err
		}
		return x.clearLower(dir)
	}
	if strings.HasPrefix(base, whiteoutMeta) {
		// Other AUFS metadata, for example ".wh..wh.plnk". Ignore it.
		return nil
	}
	target := strings.TrimPrefix(base, whiteoutPrefix)
	if target == "" || target == "." || target == ".." {
		return errors.New("invalid whiteout name")
	}
	ok, err := x.isDir(dir)
	if err != nil || !ok {
		return err
	}
	full := path.Join(dir, target)
	if _, inLayer := x.seen[full]; inLayer {
		// A whiteout hides only the files of lower layers.
		fi, err := x.root.Lstat(full)
		if err != nil || !fi.IsDir() {
			return nil
		}
		return x.clearLower(full)
	}
	return x.removeAll(full)
}

// clearLower removes everything in folder dir that is not part of the
// current layer. It goes into folders of the current layer.
func (x *extractor) clearLower(dir string) error {
	f, err := x.root.Open(dir)
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, n := range names {
		child := path.Join(dir, n)
		if _, ok := x.seen[child]; !ok {
			if err := x.removeAll(child); err != nil {
				return err
			}
			continue
		}
		fi, err := x.root.Lstat(child)
		if err != nil {
			return err
		}
		if fi.IsDir() {
			if err := x.clearLower(child); err != nil {
				return err
			}
		}
	}
	return nil
}

// isDir tells if dir exists and every element of it is a real folder. It
// refuses symbolic links.
func (x *extractor) isDir(dir string) (bool, error) {
	if _, ok := x.dirs[dir]; ok {
		return true, nil
	}
	if ok, err := x.isDir(path.Dir(dir)); err != nil || !ok {
		return ok, err
	}
	fi, err := x.root.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case fi.Mode()&fs.ModeSymlink != 0:
		return false, fmt.Errorf("parent %q is a symbolic link", dir)
	case !fi.IsDir():
		return false, fmt.Errorf("parent %q is not a folder", dir)
	}
	x.dirs[dir] = struct{}{}
	return true, nil
}

// ensureDir makes dir and its parents when they do not exist. Each
// element must be a real folder.
func (x *extractor) ensureDir(dir string) error {
	if _, ok := x.dirs[dir]; ok {
		return nil
	}
	if err := x.ensureDir(path.Dir(dir)); err != nil {
		return err
	}
	fi, err := x.root.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := x.root.Mkdir(dir, 0o755); err != nil {
			return err
		}
		// The umask of the process must not change the mode.
		if err := x.root.Chmod(dir, 0o755); err != nil {
			return err
		}
		if err := x.chown(dir, 0, 0); err != nil {
			return err
		}
	case err != nil:
		return err
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("parent %q is a symbolic link", dir)
	case !fi.IsDir():
		return fmt.Errorf("parent %q is not a folder", dir)
	}
	x.dirs[dir] = struct{}{}
	return nil
}

// removeAll removes name and everything in it.
func (x *extractor) removeAll(name string) error {
	if name == "." {
		return errors.New("cannot remove the root folder")
	}
	clear(x.dirs)
	x.dirs["."] = struct{}{}
	if err := x.root.RemoveAll(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// replace removes an existing entry at name, so that a new entry can take
// its place.
func (x *extractor) replace(name string) error {
	_, err := x.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return x.removeAll(name)
}

func (x *extractor) mkdir(name string, hdr *tar.Header) error {
	fi, err := x.root.Lstat(name)
	switch {
	case err == nil && fi.IsDir():
		// Merge with the existing folder.
	case err == nil:
		if err := x.removeAll(name); err != nil {
			return err
		}
		fallthrough
	case errors.Is(err, fs.ErrNotExist):
		if err := x.root.Mkdir(name, 0o700); err != nil {
			return err
		}
	default:
		return err
	}
	x.dirs[name] = struct{}{}
	if err := x.chown(name, hdr.Uid, hdr.Gid); err != nil {
		return err
	}
	if xattrs := userXattrs(hdr); len(xattrs) > 0 {
		if f, err := x.root.Open(name); err == nil {
			setXattrs(f, xattrs)
			f.Close()
		}
	}
	x.dirMeta = append(x.dirMeta, dirMeta{
		name:  name,
		mode:  fileMode(hdr),
		atime: accessTime(hdr),
		mtime: hdr.ModTime,
	})
	return nil
}

func (x *extractor) file(name string, hdr *tar.Header, r io.Reader) error {
	if hdr.Size < 0 {
		return errors.New("negative size")
	}
	if hdr.Size > x.max-x.written {
		return errTooLarge
	}
	if err := x.replace(name); err != nil {
		return err
	}
	f, err := x.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := x.copy(f, io.LimitReader(r, hdr.Size)); err != nil {
		f.Close()
		return err
	}
	if xattrs := userXattrs(hdr); len(xattrs) > 0 {
		setXattrs(f, xattrs)
	}
	if err := f.Close(); err != nil {
		return err
	}
	return x.meta(name, hdr, false)
}

// copy copies r to w, counts the bytes against the limit and stops when
// the context ends.
func (x *extractor) copy(w io.Writer, r io.Reader) error {
	for {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		n, err := r.Read(x.buf)
		if n > 0 {
			x.written += int64(n)
			if x.written > x.max {
				return errTooLarge
			}
			if _, werr := w.Write(x.buf[:n]); werr != nil {
				return werr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (x *extractor) symlink(name string, hdr *tar.Header) error {
	target := hdr.Linkname
	if target == "" {
		return errors.New("empty symbolic link target")
	}
	if len(target) > maxNameLen || strings.IndexByte(target, 0) >= 0 {
		return errors.New("invalid symbolic link target")
	}
	if err := x.replace(name); err != nil {
		return err
	}
	if err := x.root.Symlink(target, name); err != nil {
		return err
	}
	return x.meta(name, hdr, true)
}

func (x *extractor) hardlink(name string, hdr *tar.Header) error {
	target, err := cleanName(hdr.Linkname)
	if err != nil {
		return fmt.Errorf("hard link target: %w", err)
	}
	if target == "." || target == name {
		return errors.New("invalid hard link target")
	}
	ok, err := x.isDir(path.Dir(target))
	if err != nil {
		return fmt.Errorf("hard link target: %w", err)
	}
	if !ok {
		return fmt.Errorf("hard link target %q does not exist", target)
	}
	fi, err := x.root.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("hard link target %q does not exist", target)
	}
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return fmt.Errorf("hard link target %q is a folder", target)
	}
	if err := x.replace(name); err != nil {
		return err
	}
	// The link shares the metadata of the target.
	return x.root.Link(target, name)
}

func (x *extractor) device(dir, base, name string, hdr *tar.Header) error {
	if x.opts.SkipDevices {
		return nil
	}
	if err := x.replace(name); err != nil {
		return err
	}
	d, err := x.root.Open(dir)
	if err != nil {
		return err
	}
	err = mknodAt(d, base, hdr)
	d.Close()
	if errors.Is(err, errSkipDevice) {
		return nil
	}
	if err != nil {
		return err
	}
	return x.meta(name, hdr, false)
}

// meta sets the owner, mode and times of a non-folder entry.
func (x *extractor) meta(name string, hdr *tar.Header, symlink bool) error {
	if err := x.chown(name, hdr.Uid, hdr.Gid); err != nil {
		return err
	}
	if symlink {
		dir, base := path.Split(name)
		if dir == "" {
			dir = "."
		}
		d, err := x.root.Open(dir)
		if err != nil {
			return err
		}
		defer d.Close()
		return lutimesAt(d, base, accessTime(hdr), hdr.ModTime)
	}
	if err := x.root.Chmod(name, fileMode(hdr)); err != nil {
		return err
	}
	return x.root.Chtimes(name, accessTime(hdr), hdr.ModTime)
}

func (x *extractor) chown(name string, uid, gid int) error {
	if x.opts.Chown == nil {
		return nil
	}
	u, g, ok := x.opts.Chown(uid, gid)
	if !ok {
		return nil
	}
	return x.root.Lchown(name, u, g)
}

// finishLayer applies the folder metadata of the layer, deepest folders
// first.
func (x *extractor) finishLayer() error {
	for i := len(x.dirMeta) - 1; i >= 0; i-- {
		m := x.dirMeta[i]
		fi, err := x.root.Lstat(m.name)
		if err != nil || !fi.IsDir() {
			// A later entry removed or replaced the folder.
			continue
		}
		if err := x.root.Chmod(m.name, m.mode); err != nil {
			return fmt.Errorf("entry %q: %w", m.name, err)
		}
		if err := x.root.Chtimes(m.name, m.atime, m.mtime); err != nil {
			return fmt.Errorf("entry %q: %w", m.name, err)
		}
	}
	x.dirMeta = x.dirMeta[:0]
	return nil
}

// fileMode returns the permission bits of hdr, with setuid, setgid and
// sticky.
func fileMode(hdr *tar.Header) fs.FileMode {
	m := fs.FileMode(hdr.Mode & 0o777)
	if hdr.Mode&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if hdr.Mode&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if hdr.Mode&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	return m
}

func accessTime(hdr *tar.Header) time.Time {
	if hdr.AccessTime.IsZero() {
		return hdr.ModTime
	}
	return hdr.AccessTime
}

// userXattrs returns the "user.*" extended attributes of hdr, without
// "user.overlay.*", which overlayfs reads when the root file system is a
// lower layer.
func userXattrs(hdr *tar.Header) map[string]string {
	var out map[string]string
	for k, v := range hdr.PAXRecords {
		name, ok := strings.CutPrefix(k, "SCHILY.xattr.")
		if !ok || !strings.HasPrefix(name, "user.") || strings.HasPrefix(name, "user.overlay.") {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = v
	}
	return out
}
