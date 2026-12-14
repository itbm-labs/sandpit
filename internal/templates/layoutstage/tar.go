package layoutstage

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// maxSkipped is the largest number of tar entries that StageTar skips:
// folder entries and global headers.
const maxSkipped = 16

// StageTar reads an OCI image layout as a tar stream from r, writes it into
// the empty folder dir with a Stager, and returns the digest that Finish
// returns. The tar stream can have the folder entries ".", "blobs" and
// "blobs/sha256", and names can start with "./". All other entries must be
// regular files that Add accepts. StageTar refuses links, devices and all
// other entry types. It stops at the end of the tar archive and does not
// read data after it.
func StageTar(ctx context.Context, dir string, r io.Reader, o Options) (string, error) {
	s, err := NewStager(dir, o)
	if err != nil {
		return "", err
	}
	defer s.Close()
	tr := tar.NewReader(r)
	skipped := 0
	for n := 1; ; n++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", tarError(err)
		}
		name := tarName(hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeXGlobalHeader, tar.TypeDir:
			if hdr.Typeflag == tar.TypeDir && name != "" && name != "blobs" && name != "blobs/sha256" {
				return "", fmt.Errorf("%w: the folder %s is not allowed in a layout", ErrInvalid, quote(hdr.Name))
			}
			skipped++
			if skipped > maxSkipped {
				return "", fmt.Errorf("%w: the tar stream has more than %d folder entries", ErrInvalid, maxSkipped)
			}
		case tar.TypeReg:
			if err := s.Add(name, hdr.Size, ctxReader{ctx, tarReader{tr}}); err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("%w: the entry number %d (%s) is not a regular file or a folder", ErrInvalid, n, quote(hdr.Name))
		}
	}
	return s.Finish()
}

// tarName removes the "./" at the start and the "/" at the end of a name.
// It gives "" for the top folder.
func tarName(name string) string {
	for strings.HasPrefix(name, "./") {
		name = name[2:]
	}
	name = strings.TrimSuffix(name, "/")
	if name == "." {
		return ""
	}
	return name
}

// tarError converts an error of the tar reader. The text of a tar error
// can quote a name from the stream, so tarError does not copy it.
func tarError(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: the tar stream ends in the middle of an entry", ErrInvalid)
	}
	if strings.HasPrefix(err.Error(), "archive/tar:") {
		return fmt.Errorf("%w: the tar stream is not valid", ErrInvalid)
	}
	return fmt.Errorf("layoutstage: read the tar stream: %w", err)
}

// tarReader converts the errors of the data of a tar entry.
type tarReader struct{ r io.Reader }

func (t tarReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = tarError(err)
	}
	return n, err
}

// ctxReader stops reading when the context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
