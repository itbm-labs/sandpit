//go:build linux

package overlay

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// copyChunk is the size of each read when ReviewList and ReviewTar copy a
// file. They check the context after each chunk.
const copyChunk = 256 << 10

// ReviewList lists the entries of the upper layer at upper for review mode,
// in the order of Walk. It calls fn for each entry. Each entry passes
// guestproto.CheckReviewEntry.
//
// ReviewList hashes each file with SHA-256 while o.HashBudget lasts. A file
// that changes while ReviewList reads it gets no SHA-256. Review mode cannot
// show some names exactly: a name that is not valid UTF-8 or has a
// backslash. For such an entry, a question mark replaces each such byte of
// the path and the link target, and RawName is set. A file with a metacopy
// attribute gets Redirect, because its data is not in the upper layer.
//
// When the upper layer has more than o.MaxEntries entries, ReviewList stops
// and returns true. An error of fn stops the list, and ReviewList returns
// it.
func ReviewList(ctx context.Context, upper string, o ReviewOptions, fn func(guestproto.ReviewEntry) error) (bool, error) {
	max := o.MaxEntries
	if max <= 0 || max > guestproto.MaxReviewEntries {
		max = guestproto.MaxReviewEntries
	}
	budget := o.HashBudget
	if budget == 0 {
		budget = guestproto.MaxReviewHashBytes
	}
	return Walk(ctx, upper, WalkOptions{UserXattr: o.UserXattr, MaxEntries: max}, func(e Entry, open func() (*os.File, error)) error {
		re := reviewEntry(e)
		if e.Type == TypeFile && budget >= 0 && e.Size <= budget {
			budget -= e.Size
			sum, err := hashFile(ctx, e, open)
			if err != nil {
				return err
			}
			re.SHA256 = sum
		}
		if err := guestproto.CheckReviewEntry(re); err != nil {
			return fmt.Errorf("the entry %s of the upper layer: %w", quotePath(re.Path), err)
		}
		return fn(re)
	})
}

// WriteReviewList writes the list of ReviewList to w as
// guestproto.ReviewBatch frames: the stream of guestproto.OpReviewList. The
// last batch has Done set, and also Truncated when the list stopped at
// o.MaxEntries. After an error, the stream has no last batch. It returns
// true when the list is truncated.
func WriteReviewList(ctx context.Context, upper string, o ReviewOptions, w io.Writer) (bool, error) {
	var pending []guestproto.ReviewEntry
	flush := func(done, truncated bool) error {
		rest := pending
		for len(rest) > 0 || done {
			n, err := guestproto.WriteReviewBatch(w, rest, done, truncated)
			if err != nil {
				return err
			}
			rest = rest[n:]
			if len(rest) == 0 {
				break
			}
		}
		pending = pending[:0]
		return nil
	}
	truncated, err := ReviewList(ctx, upper, o, func(e guestproto.ReviewEntry) error {
		pending = append(pending, e)
		if len(pending) < guestproto.MaxReviewBatch {
			return nil
		}
		return flush(false, false)
	})
	if err != nil {
		return truncated, err
	}
	return truncated, flush(true, truncated)
}

// WriteBootList writes the entries of the upper layer at upper to the file
// name in the folder dir, with no SHA-256: the frames of WriteReviewList.
// The start of a sandbox calls it after Prune and before the mount of the
// overlay. The daemon then knows which entries the prune removed, and which
// entries the sandbox had before the start (guestproto.OpReviewBoot). The
// caller first removes the list of the start before (RemoveBootList), so a
// list is always the list of the last start.
//
// Only the owner can read the file. dir must not be a folder that the
// sandbox can write. After an error, there is no file.
func WriteBootList(ctx context.Context, upper, dir, name string, userXattr bool) error {
	tmp := filepath.Join(dir, name+".tmp")
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, copyChunk)
	_, err = WriteReviewList(ctx, upper, ReviewOptions{UserXattr: userXattr, HashBudget: -1}, bw)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// RemoveBootList removes the list of WriteBootList in the folder dir. A
// missing list is no error.
func RemoveBootList(dir, name string) error {
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// reviewEntry converts an entry of Walk. It does not set SHA256.
func reviewEntry(e Entry) guestproto.ReviewEntry {
	re := guestproto.ReviewEntry{
		Path:    reviewText(e.Path),
		Type:    string(e.Type),
		Mode:    e.Perm(),
		RawName: e.RawName,
	}
	switch e.Type {
	case TypeFile:
		re.Size = e.Size
		re.Redirect = e.Redirect || e.Metacopy
	case TypeDir:
		re.Opaque = e.Opaque
		re.Redirect = e.Redirect
	case TypeSymlink:
		re.Link = reviewText(e.Link)
	}
	since := e.BirthTime
	if since.IsZero() {
		since = e.ChangeTime
	}
	if ns := since.UnixNano(); ns > 0 {
		re.Since = ns
	}
	return re
}

// reviewText replaces each byte that is not part of valid UTF-8, and each
// backslash, with a question mark. The result has the same length.
func reviewText(s string) string {
	if reviewSafe(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && size == 1 || r == '\\' {
			b.WriteByte('?')
		} else {
			b.WriteString(s[:size])
		}
		s = s[size:]
	}
	return b.String()
}

// hashFile gives the hex SHA-256 of the file of e. It gives an empty string
// when the file went away or changed while hashFile read it.
func hashFile(ctx context.Context, e Entry, open func() (*os.File, error)) (string, error) {
	f, err := open()
	if errors.Is(err, errGone) || errors.Is(err, errChanged) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := copyContext(ctx, h, f, e.Size)
	if err != nil {
		return "", fmt.Errorf("read %s in the upper layer: %w", quotePath(e.Path), err)
	}
	if n != e.Size {
		return "", nil
	}
	st, err := statAt(int(f.Fd()), "")
	if err != nil {
		return "", fmt.Errorf("stat %s in the upper layer: %w", quotePath(e.Path), err)
	}
	if st.size != e.Size || !st.mtime.Equal(e.ModTime) || !st.ctime.Equal(e.ChangeTime) {
		return "", nil
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// copyContext copies at most n bytes from r to w. It stops early at the end
// of r, and when ctx ends. It returns the number of bytes that it copied.
func copyContext(ctx context.Context, w io.Writer, r io.Reader, n int64) (int64, error) {
	var done int64
	for done < n {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		c, err := io.CopyN(w, r, min(n-done, copyChunk))
		done += c
		if errors.Is(err, io.EOF) {
			return done, nil
		}
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// ReviewTar writes a tar stream of the named entries of the upper layer at
// upper to w, in the order of paths. This is the stream of
// guestproto.OpReviewGet. Each path must pass guestproto.CleanReviewPath,
// and paths can have at most guestproto.MaxReviewGetPaths items.
//
// The name of each tar entry is its path, with a "/" after a folder. A tar
// entry has the type, the permission bits (07777), the time of the last
// change of the data, and for a file the size and the data. ReviewTar writes
// a hard link as a separate file. When a file gets smaller while ReviewTar
// copies it, ReviewTar adds zero bytes, so the stream stays valid; the
// SHA-256 then shows the change.
//
// ReviewTar opens each name with openat and O_NOFOLLOW, relative to its
// parent. It refuses a path that has a symbolic link, or another file
// system, in a parent. It refuses a whiteout, a file with a metacopy
// attribute, a FIFO, a socket and a device, and a symbolic link with a
// target that is not valid UTF-8. userXattr selects the attribute prefix,
// as for Walk.
func ReviewTar(ctx context.Context, upper string, paths []string, userXattr bool, w io.Writer) error {
	if len(paths) > guestproto.MaxReviewGetPaths {
		return fmt.Errorf("the request has %d paths, more than %d", len(paths), guestproto.MaxReviewGetPaths)
	}
	for i, p := range paths {
		if _, err := guestproto.CleanReviewPath(p); err != nil {
			return fmt.Errorf("path %d: %w", i, err)
		}
	}
	rootfd, err := openRoot(upper)
	if err != nil {
		return err
	}
	defer unix.Close(rootfd)
	st, err := statAt(rootfd, "")
	if err != nil {
		return &os.PathError{Op: "stat", Path: upper, Err: err}
	}
	t := &tarWriter{tw: tar.NewWriter(w), root: rootfd, dev: st.dev, prefix: xattrPrefix(userXattr)}
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := t.add(ctx, p); err != nil {
			return err
		}
	}
	return t.tw.Close()
}

// tarWriter is the state of one ReviewTar call.
type tarWriter struct {
	tw     *tar.Writer
	root   int
	dev    devID
	prefix string
}

// add writes the entry p.
func (t *tarWriter) add(ctx context.Context, p string) error {
	parent, name := splitPath(p)
	pfd, err := resolveDir(t.root, parent, t.dev)
	if err != nil {
		return resolveError(p, err)
	}
	defer unix.Close(pfd)
	st, err := statAt(pfd, name)
	if err != nil {
		return resolveError(p, err)
	}
	if st.dev != t.dev {
		return fmt.Errorf("the upper layer has another file system at %s", quotePath(p))
	}
	hdr := &tar.Header{Name: p, Mode: int64(st.mode & 0o7777), ModTime: st.mtime}
	switch st.mode & unix.S_IFMT {
	case unix.S_IFREG:
		return t.addFile(ctx, pfd, name, p, st, hdr)
	case unix.S_IFDIR:
		hdr.Typeflag = tar.TypeDir
		hdr.Name += "/"
	case unix.S_IFLNK:
		link, err := readlinkAt(pfd, name)
		if err != nil {
			return linkError(p, err)
		}
		if !utf8.ValidString(link) {
			return fmt.Errorf("the link target of %s in the upper layer is not valid UTF-8", quotePath(p))
		}
		hdr.Typeflag = tar.TypeSymlink
		hdr.Linkname = link
	default:
		return fmt.Errorf("%s in the upper layer is not a file, a folder or a symbolic link", quotePath(p))
	}
	return t.tw.WriteHeader(hdr)
}

// addFile writes the regular file name of the folder pfd.
func (t *tarWriter) addFile(ctx context.Context, pfd int, name, p string, st fileStat, hdr *tar.Header) error {
	fd, err := openFileFD(pfd, name, p, st.ino, t.dev)
	if errors.Is(err, errGone) {
		return resolveError(p, err)
	}
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), p)
	defer f.Close()
	if st.size == 0 {
		wh, err := hasXattr(fd, t.prefix+xattrWhiteout)
		if err != nil {
			return fmt.Errorf("read the attributes of %s: %w", quotePath(p), err)
		}
		if wh {
			return fmt.Errorf("%s in the upper layer is not a file, a folder or a symbolic link", quotePath(p))
		}
	}
	mc, err := hasXattr(fd, t.prefix+xattrMetacopy)
	if err != nil {
		return fmt.Errorf("read the attributes of %s: %w", quotePath(p), err)
	}
	if mc {
		return fmt.Errorf("the data of %s is not in the upper layer", quotePath(p))
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		return err
	}
	cur, err := statAt(fd, "")
	if err != nil {
		return fmt.Errorf("stat %s in the upper layer: %w", quotePath(p), err)
	}
	hdr.Typeflag = tar.TypeReg
	hdr.Size = cur.size
	hdr.ModTime = cur.mtime
	if err := t.tw.WriteHeader(hdr); err != nil {
		return err
	}
	n, err := copyContext(ctx, t.tw, f, cur.size)
	if err != nil {
		return err
	}
	if n < cur.size {
		_, err = io.CopyN(t.tw, zeroReader{}, cur.size-n)
	}
	return err
}

// zeroReader gives zero bytes.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// splitPath splits a relative path into its parent folder and its last
// name. The parent of a name at the top is "".
func splitPath(p string) (string, string) {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i], p[i+1:]
	}
	return "", p
}

// resolveDir opens the folder rel under the folder rootfd, one name at a
// time with O_NOFOLLOW. Each folder must be on the device dev. With an empty
// rel, it opens rootfd again. A symbolic link in rel gives ELOOP or ENOTDIR,
// and another file system gives errMount.
func resolveDir(rootfd int, rel string, dev devID) (int, error) {
	fd, err := unix.Openat(rootfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for rest := rel; rest != ""; {
		name, after, _ := strings.Cut(rest, "/")
		rest = after
		next, err := openDirAt(fd, name)
		unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
		st, err := statAt(fd, "")
		if err != nil {
			unix.Close(fd)
			return -1, err
		}
		if st.dev != dev {
			unix.Close(fd)
			return -1, errMount
		}
	}
	return fd, nil
}

// resolveError gives the error of a failed lookup of the path p.
func resolveError(p string, err error) error {
	switch {
	case errors.Is(err, unix.ENOENT), errors.Is(err, errGone):
		return fmt.Errorf("%s is not in the upper layer", quotePath(p))
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return fmt.Errorf("a parent of %s in the upper layer is not a folder", quotePath(p))
	case errors.Is(err, errMount):
		return fmt.Errorf("a parent of %s in the upper layer is on another file system", quotePath(p))
	}
	return fmt.Errorf("open %s in the upper layer: %w", quotePath(p), err)
}
