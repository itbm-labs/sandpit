package review

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// readGuestTar reads the tar stream of guestproto.OpReviewGet from r. The
// stream comes from the guest, so it is untrusted. want holds the entries
// of the request, in the order of the request: files, folders and symbolic
// links. For each entry, readGuestTar calls fn with the item of want and a
// reader of the content (empty for a folder or a link). fn need not read
// all of it: readGuestTar reads and checks the rest.
//
// readGuestTar checks:
//
//   - one tar entry for each item of want, in the same order, and no other
//     entry;
//   - the name: the path, with a "/" after a folder;
//   - the type, the permission bits and the link target, as in want;
//   - the size of a file: as in want, and at most max;
//   - the SHA-256 of the content of a file, when want has one. The content
//     reader then gives errChanged in place of io.EOF when the SHA-256 is
//     not the same, so fn must not use the content before it reads io.EOF.
//
// A check that fails stops the read with an error. The errors do not quote
// the stream.
func readGuestTar(ctx context.Context, r io.Reader, want []guestproto.ReviewEntry, max int64, fn func(e *guestproto.ReviewEntry, data io.Reader) error) error {
	if len(want) > guestproto.MaxReviewGetPaths {
		return fmt.Errorf("the request has %d paths, more than %d", len(want), guestproto.MaxReviewGetPaths)
	}
	for i := range want {
		w := &want[i]
		if err := guestproto.CheckReviewEntry(*w); err != nil {
			return fmt.Errorf("request entry %d: %w", i, err)
		}
		switch w.Type {
		case guestproto.ReviewFile, guestproto.ReviewDirectory, guestproto.ReviewSymlink:
		default:
			return fmt.Errorf("request entry %d is not a file, a folder or a symbolic link", i)
		}
		if w.Type == guestproto.ReviewFile && w.Size > max {
			return fmt.Errorf("request entry %d is larger than %d bytes", i, max)
		}
	}
	tr := tar.NewReader(r)
	for i := range want {
		if err := ctx.Err(); err != nil {
			return err
		}
		w := &want[i]
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("the sandbox sent %d of %d entries", i, len(want))
		}
		if err != nil {
			return cleanErr("read the tar stream from the sandbox", err)
		}
		if err := checkGuestHeader(hdr, w, max); err != nil {
			return fmt.Errorf("the tar stream from the sandbox, entry %d (%s): %w", i, quote(w.Path), err)
		}
		v := &verifier{ctx: ctx, r: tr}
		if w.Type == guestproto.ReviewFile {
			v.left = hdr.Size
			v.want = w.SHA256
			v.sum = sha256.New()
		}
		if err := fn(w, v); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, v); err != nil {
			return fmt.Errorf("%s: %w", quote(w.Path), err)
		}
	}
	if _, err := tr.Next(); !errors.Is(err, io.EOF) {
		if err != nil {
			return cleanErr("read the tar stream from the sandbox", err)
		}
		return fmt.Errorf("the sandbox sent more than %d entries", len(want))
	}
	return nil
}

// checkGuestHeader checks a tar header from the guest against the entry w
// of the request.
func checkGuestHeader(hdr *tar.Header, w *guestproto.ReviewEntry, max int64) error {
	name := w.Path
	if w.Type == guestproto.ReviewDirectory {
		name += "/"
	}
	if hdr.Name != name {
		return errors.New("the name is not the name of the request")
	}
	if hdr.Mode < 0 || uint32(hdr.Mode)&0o7777 != w.Mode || hdr.Mode&^0o7777 != 0 {
		return errChanged
	}
	switch w.Type {
	case guestproto.ReviewFile:
		if hdr.Typeflag != tar.TypeReg {
			return errChanged
		}
		if hdr.Size < 0 || hdr.Size > max {
			return fmt.Errorf("the file is larger than %d bytes", max)
		}
		if hdr.Size != w.Size {
			return errChanged
		}
	case guestproto.ReviewDirectory:
		if hdr.Typeflag != tar.TypeDir {
			return errChanged
		}
	case guestproto.ReviewSymlink:
		if hdr.Typeflag != tar.TypeSymlink || hdr.Linkname != w.Link {
			return errChanged
		}
	}
	return nil
}

// verifier reads the content of one tar entry and checks its SHA-256 at
// the end.
type verifier struct {
	ctx  context.Context
	r    io.Reader
	left int64
	want string
	sum  hash.Hash
	err  error
}

// Read reads content. At the end of the content, it gives io.EOF when the
// SHA-256 is the one of the request, and errChanged otherwise.
func (v *verifier) Read(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}
	if v.left == 0 {
		v.err = v.end()
		return 0, v.err
	}
	if err := v.ctx.Err(); err != nil {
		v.err = err
		return 0, err
	}
	if int64(len(p)) > v.left {
		p = p[:v.left]
	}
	n, err := v.r.Read(p)
	v.left -= int64(n)
	v.sum.Write(p[:n])
	switch {
	case v.left == 0:
		if end := v.end(); end != io.EOF {
			v.err = end
			return n, end
		}
		return n, nil
	case errors.Is(err, io.EOF):
		v.err = io.ErrUnexpectedEOF
		return n, v.err
	case err != nil:
		v.err = cleanErr("read the tar stream from the sandbox", err)
		return n, v.err
	}
	return n, nil
}

// end checks the SHA-256 at the end of the content. It gives io.EOF when
// the content is good.
func (v *verifier) end() error {
	if v.sum == nil || v.want == "" {
		return io.EOF
	}
	if hex.EncodeToString(v.sum.Sum(nil)) != v.want {
		return errChanged
	}
	return io.EOF
}

// forEachContent calls fn for each change of changes, in order. For each
// change where need gives true, it gets the content of the sandbox file
// with f (in batches of at most guestproto.MaxReviewGetPaths paths), and
// gives it to fn. For the other changes, fn gets nil. A change that needs
// content must have an upper file entry of at most max bytes.
func forEachContent(ctx context.Context, changes []*Change, f Fetcher, max int64, need func(*Change) bool, fn func(c *Change, data []byte) error) error {
	for i := 0; i < len(changes); {
		var want []guestproto.ReviewEntry
		var at []int
		j := i
		for ; j < len(changes) && len(want) < guestproto.MaxReviewGetPaths; j++ {
			if c := changes[j]; need(c) {
				if c.entry == nil || c.entry.Type != guestproto.ReviewFile {
					return fmt.Errorf("the change %s has no sandbox file", quote(c.Path))
				}
				want = append(want, *c.entry)
				at = append(at, j)
			}
		}
		next := i
		if len(want) > 0 {
			if f == nil {
				return errors.New("the diff needs the content of sandbox files, but there is no fetcher")
			}
			paths := make([]string, len(want))
			for k := range want {
				paths[k] = want[k].Path
			}
			rc, err := f.Fetch(ctx, paths)
			if err != nil {
				return cleanErr("get the files of the sandbox", err)
			}
			pos := 0
			err = readGuestTar(ctx, rc, want, max, func(e *guestproto.ReviewEntry, r io.Reader) error {
				k := at[pos]
				pos++
				for ; next < k; next++ {
					if err := fn(changes[next], nil); err != nil {
						return err
					}
				}
				next = k + 1
				var b bytes.Buffer
				if _, err := b.ReadFrom(r); err != nil {
					return fmt.Errorf("%s: %w", quote(e.Path), err)
				}
				return fn(changes[k], b.Bytes())
			})
			rc.Close()
			if err != nil {
				return err
			}
		}
		for ; next < j; next++ {
			if err := fn(changes[next], nil); err != nil {
				return err
			}
		}
		i = j
	}
	return nil
}
