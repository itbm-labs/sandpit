//go:build linux

package overlay

import (
	"archive/tar"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The names of the OCI whiteout files. A file ".wh.<name>" removes the
// entry <name> of the lower layers. A file ".wh..wh..opq" in a folder hides
// all entries of the lower layers in that folder.
const (
	whiteoutPrefix = ".wh."
	opaqueMarker   = ".wh..wh..opq"
)

// capXattr is the only extended attribute that a layer keeps. Its PAX key
// is paxCapability.
const (
	capXattr      = "security.capability"
	paxCapability = "SCHILY.xattr." + capXattr
)

// The revisions of a file capability (struct vfs_cap_data and
// vfs_ns_cap_data in linux/capability.h), and the size of each.
const (
	capRevisionMask = 0xff000000
	capRevision1    = 0x01000000
	capRevision2    = 0x02000000
	capRevision3    = 0x03000000
	capSize1        = 12
	capSize2        = 20
	capSize3        = 24
)

// tarBlock is the block size of a tar stream.
const tarBlock = 512

// WriteLayer writes the upper layer at upper to w as one uncompressed OCI
// image layer: a tar stream of the changes. It reads the upper layer with
// Walk, so it never follows a symbolic link, and the entries come in the
// order of Walk: a folder comes before the entries in it.
//
// The conversions:
//
//   - A whiteout of either form becomes an empty file ".wh.<name>".
//   - An opaque folder gets an empty file ".wh..wh..opq" after the folder
//     entry. The opaque value "x" is not opaque.
//   - An entry with a redirect or a metacopy attribute stops WriteLayer
//     with an error that matches ErrRedirect and names the path.
//   - A file keeps only the "security.capability" attribute. A version 3
//     capability gets its root ID from o.MapOwner; when that root ID is
//     guest root, the capability becomes version 2.
//   - Hard links between files of the layer stay hard links: the second
//     path becomes a link entry to the first path.
//   - A FIFO stays a FIFO. WriteLayer skips sockets, devices and entries
//     with a name that starts with ".wh.", because a layer cannot hold
//     them, and lists their paths in LayerStats.Skipped.
//   - The owners come from o.MapOwner. Each entry keeps its permission
//     bits (07777) and its time of the last change of the data, in
//     seconds.
//
// The tar names are relative paths with no leading "/". A folder name ends
// with "/". The root folder of the upper layer is not in the layer.
//
// When the layer gets larger than o.MaxBytes or o.MaxEntries, WriteLayer
// stops with an error that matches ErrLimit. The data that it wrote then is
// not a complete tar stream.
func WriteLayer(ctx context.Context, upper string, o LayerOptions, w io.Writer) (LayerStats, error) {
	lw := &layerWriter{
		ctx:   ctx,
		o:     o,
		out:   &limitWriter{w: w, max: o.MaxBytes},
		links: map[uint64]string{},
	}
	lw.tw = tar.NewWriter(lw.out)
	walkMax := 0
	if o.MaxEntries > 0 {
		walkMax = int(min(o.MaxEntries, int64(math.MaxInt)))
	}
	trunc, err := Walk(ctx, upper, WalkOptions{UserXattr: o.UserXattr, MaxEntries: walkMax, Exclude: o.Exclude}, lw.add)
	if err == nil && trunc {
		err = fmt.Errorf("the upper layer has more than %d entries: %w", o.MaxEntries, ErrLimit)
	}
	if err == nil {
		err = lw.tw.Close()
	}
	return LayerStats{Entries: lw.entries, Bytes: lw.out.n, Skipped: lw.skipped}, err
}

// layerWriter is the state of one WriteLayer call.
type layerWriter struct {
	ctx     context.Context
	o       LayerOptions
	out     *limitWriter
	tw      *tar.Writer
	entries int64
	skipped []string
	// links maps the inode of a file with more than one link to the
	// first path of the layer that has it.
	links map[uint64]string
}

// add writes the tar entries of one entry of the upper layer. It is the
// walk function.
func (lw *layerWriter) add(e Entry, open func() (*os.File, error)) error {
	dir, name := splitPath(e.Path)
	if strings.HasPrefix(name, whiteoutPrefix) {
		// An image layer reads such a name as a whiteout.
		lw.skip(e.Path)
		if e.Type == TypeDir {
			return fs.SkipDir
		}
		return nil
	}
	switch {
	case e.Redirect:
		return fmt.Errorf("%s in the upper layer has a redirect attribute: %w", quotePath(e.Path), ErrRedirect)
	case e.Metacopy:
		return fmt.Errorf("the data of %s is not in the upper layer (a metacopy attribute): %w", quotePath(e.Path), ErrRedirect)
	}
	hdr := &tar.Header{Name: e.Path, Mode: int64(e.Perm()), ModTime: e.ModTime}
	switch e.Type {
	case TypeWhiteout:
		hdr.Typeflag = tar.TypeReg
		hdr.Name = joinPath(dir, whiteoutPrefix+name)
		hdr.Mode = 0
		return lw.write(hdr)
	case TypeDir, TypeFile, TypeSymlink:
	case TypeOther:
		if e.Mode&unix.S_IFMT != unix.S_IFIFO {
			lw.skip(e.Path)
			return nil
		}
	default:
		return fmt.Errorf("%s in the upper layer has the unknown type %q", quotePath(e.Path), e.Type)
	}
	uid, gid, err := lw.owner(e)
	if err != nil {
		return err
	}
	hdr.Uid, hdr.Gid = uid, gid
	switch e.Type {
	case TypeDir:
		hdr.Typeflag = tar.TypeDir
		hdr.Name += "/"
		if err := lw.write(hdr); err != nil {
			return err
		}
		if !e.Opaque {
			return nil
		}
		return lw.write(&tar.Header{Typeflag: tar.TypeReg, Name: joinPath(e.Path, opaqueMarker), ModTime: e.ModTime})
	case TypeSymlink:
		hdr.Typeflag = tar.TypeSymlink
		hdr.Linkname = e.Link
		return lw.write(hdr)
	case TypeOther:
		hdr.Typeflag = tar.TypeFifo
		return lw.write(hdr)
	}
	return lw.addFile(e, open, hdr)
}

// addFile writes a regular file, or a link entry to an earlier path of the
// same inode.
func (lw *layerWriter) addFile(e Entry, open func() (*os.File, error), hdr *tar.Header) error {
	if e.Nlink > 1 {
		if first, ok := lw.links[e.Ino]; ok {
			hdr.Typeflag = tar.TypeLink
			hdr.Linkname = first
			return lw.write(hdr)
		}
	}
	f, err := open()
	if errors.Is(err, errGone) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	fd := int(f.Fd())
	st, err := statAt(fd, "")
	if err != nil {
		return fmt.Errorf("stat %s in the upper layer: %w", quotePath(e.Path), err)
	}
	if err := lw.room(st.size); err != nil {
		return err
	}
	capData, err := readCapability(fd)
	if err != nil {
		return fmt.Errorf("read the capability of %s: %w", quotePath(e.Path), err)
	}
	if capData = lw.mapCapability(capData); capData != nil {
		hdr.PAXRecords = map[string]string{paxCapability: string(capData)}
	}
	hdr.Typeflag = tar.TypeReg
	hdr.Size = st.size
	hdr.ModTime = st.mtime
	if err := lw.write(hdr); err != nil {
		return err
	}
	n, err := copyContext(lw.ctx, lw.tw, f, st.size)
	if err != nil {
		if errors.Is(err, ErrLimit) || lw.ctx.Err() != nil {
			return err
		}
		return fmt.Errorf("read %s in the upper layer: %w", quotePath(e.Path), err)
	}
	if n < st.size {
		// The file got smaller. Zero bytes keep the stream valid.
		if _, err := io.CopyN(lw.tw, zeroReader{}, st.size-n); err != nil {
			return err
		}
	}
	if e.Nlink > 1 {
		lw.links[e.Ino] = e.Path
	}
	return nil
}

// write writes one tar header, and counts it against o.MaxEntries.
func (lw *layerWriter) write(hdr *tar.Header) error {
	if lw.o.MaxEntries > 0 && lw.entries >= lw.o.MaxEntries {
		return fmt.Errorf("the layer has more than %d entries: %w", lw.o.MaxEntries, ErrLimit)
	}
	if err := lw.tw.WriteHeader(hdr); err != nil {
		return err
	}
	lw.entries++
	return nil
}

// room checks that a file of size bytes fits into o.MaxBytes, before
// WriteLayer reads it.
func (lw *layerWriter) room(size int64) error {
	max := lw.o.MaxBytes
	if max <= 0 {
		return nil
	}
	if size > max || lw.out.n+tarBlock+(size+tarBlock-1)/tarBlock*tarBlock > max {
		return fmt.Errorf("the layer has more than %s: %w", termtext.Size(max), ErrLimit)
	}
	return nil
}

// owner gives the owner of e in the layer.
func (lw *layerWriter) owner(e Entry) (int, int, error) {
	if lw.o.MapOwner == nil {
		return e.UID, e.GID, nil
	}
	uid, gid, ok := lw.o.MapOwner(e.UID, e.GID)
	if !ok {
		return 0, 0, fmt.Errorf("the owner %d:%d of %s in the upper layer has no ID in the guest", e.UID, e.GID, quotePath(e.Path))
	}
	return uid, gid, nil
}

// skip records the path of an entry that the layer cannot hold.
func (lw *layerWriter) skip(p string) {
	if len(lw.skipped) < MaxSkipped {
		lw.skipped = append(lw.skipped, p)
	}
}

// mapCapability gives the capability that the layer keeps. It drops a
// value that is not a valid capability. A version 3 capability gets its
// root ID from o.MapOwner, and becomes version 2 when that root ID is 0.
// It drops a version 3 capability with a root ID that has no guest ID.
func (lw *layerWriter) mapCapability(v []byte) []byte {
	if len(v) < 4 {
		return nil
	}
	magic := binary.LittleEndian.Uint32(v)
	switch magic & capRevisionMask {
	case capRevision1:
		if len(v) == capSize1 {
			return v
		}
	case capRevision2:
		if len(v) == capSize2 {
			return v
		}
	case capRevision3:
		if len(v) != capSize3 {
			return nil
		}
		root := int(binary.LittleEndian.Uint32(v[capSize2:]))
		if lw.o.MapOwner != nil {
			r, _, ok := lw.o.MapOwner(root, 0)
			if !ok || r < 0 || r > math.MaxUint32 {
				return nil
			}
			root = r
		}
		if root == 0 {
			out := append([]byte(nil), v[:capSize2]...)
			binary.LittleEndian.PutUint32(out, magic&^capRevisionMask|capRevision2)
			return out
		}
		out := append([]byte(nil), v...)
		binary.LittleEndian.PutUint32(out[capSize2:], uint32(root))
		return out
	}
	return nil
}

// readCapability reads the "security.capability" attribute of the file
// fd. It gives nil when the file has none, when the file system has no
// such attributes, and when the kernel cannot show it in this user
// namespace.
func readCapability(fd int) ([]byte, error) {
	buf := make([]byte, 64)
	n, err := unix.Fgetxattr(fd, capXattr, buf)
	switch {
	case err == nil:
		return buf[:n], nil
	case errors.Is(err, unix.ENODATA), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.ERANGE),
		errors.Is(err, unix.EOVERFLOW), errors.Is(err, unix.EINVAL):
		return nil, nil
	}
	return nil, err
}

// limitWriter counts the bytes that it writes to w. A write that goes over
// max fails with an error that matches ErrLimit, and writes nothing.
type limitWriter struct {
	w      io.Writer
	n, max int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.max > 0 && int64(len(p)) > l.max-l.n {
		return 0, fmt.Errorf("the layer has more than %s: %w", termtext.Size(l.max), ErrLimit)
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}
