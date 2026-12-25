package savelayer

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
)

// maxScanJSON is the largest manifest or config that an ImageScanner reads.
const maxScanJSON = 16 << 20

// ImageScanner looks for patterns in a complete image, before the image
// leaves the host or before a build result becomes a template. It changes
// nothing. Give it each blob of the image, then read the result. An
// ImageScanner is not safe for concurrent use.
//
// The blobs are untrusted. The scanner limits the bytes that it reads, and
// it cleans each path in a finding, as Filter does.
type ImageScanner struct {
	sc     *Scanner
	limit  int64
	n      int64 // the uncompressed bytes of all blobs
	stream *Stream
	buf    []byte
	res    Result
}

// NewImageScanner returns a scanner for one image. maxBytes limits the
// uncompressed size of all its blobs. Zero or less means
// unpack.DefaultMaxBytes.
func NewImageScanner(sc *Scanner, maxBytes int64) *ImageScanner {
	if maxBytes <= 0 {
		maxBytes = unpack.DefaultMaxBytes
	}
	return &ImageScanner{sc: sc, limit: maxBytes, stream: sc.NewStream(), buf: make([]byte, copyBuf)}
}

// Result returns the findings of all blobs. Only Entries, Bytes, Findings
// and FindingFiles have a value.
func (s *ImageScanner) Result() Result {
	r := s.res
	r.Findings = slices.Clone(s.res.Findings)
	r.Bytes = s.n
	return r
}

// Blob reads one blob of the image: a layer, with or without a gzip or zstd
// compression, or a JSON document such as the config. what names a JSON
// document in a finding, for example "the image config". A finding is not
// an error. A blob that the scanner cannot read completely is an error,
// because the scanner then cannot tell that it has no secret: a larger blob
// than the limit matches ErrLimit, and a blob that is not a tar and not a
// JSON document matches ErrInvalid.
func (s *ImageScanner) Blob(ctx context.Context, what string, r io.Reader) error {
	cr := &countReader{r: ctxReader{ctx, r}, max: s.limit}
	d, closer, err := unpack.Decompress(cr)
	if err != nil {
		return s.readErr(ctx, err)
	}
	defer closer()
	// The compressed bytes have their own count: the limit is for the bytes
	// after the decompression.
	left := &countReader{r: ctxReader{ctx, d}, n: s.n, max: s.limit}
	defer func() { s.n = left.n }()
	br := bufio.NewReaderSize(left, copyBuf)
	head, err := br.Peek(tarBlock)
	if err != nil && !errors.Is(err, io.EOF) {
		return s.readErr(ctx, err)
	}
	if len(head) == 0 {
		return nil
	}
	// A tar starts with the name of its first entry, for example "[id].js".
	isTar := len(head) == tarBlock && bytes.HasPrefix(head[tarMagic:], []byte("ustar"))
	if !isTar && (head[0] == '{' || head[0] == '[') {
		err = s.json(what, br)
	} else {
		err = s.layer(br)
	}
	if err != nil {
		return s.readErr(ctx, err)
	}
	return nil
}

const (
	// tarBlock is the size of a tar header, and tarMagic is the offset of
	// "ustar" in it.
	tarBlock = 512
	tarMagic = 257
)

// ctxReader stops a read when the context ends.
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

// readErr makes the error of a blob: the end of the context, ErrLimit or
// ErrInvalid.
func (s *ImageScanner) readErr(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.Is(err, ErrLimit), errors.Is(err, ErrInvalid):
		return err
	}
	return fmt.Errorf("%s: %w", cleanPath(err.Error()), ErrInvalid)
}

// json scans a JSON document: its text, and each string with its escapes
// decoded. A secret with a quotation mark or "&" is not in the text as it
// is.
func (s *ImageScanner) json(what string, r io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(r, maxScanJSON+1))
	if err != nil {
		return err
	}
	if len(b) > maxScanJSON {
		return fmt.Errorf("a JSON document has more than %d bytes: %w", maxScanJSON, ErrLimit)
	}
	if !json.Valid(b) {
		return fmt.Errorf("a JSON document is not valid: %w", ErrInvalid)
	}
	s.res.Entries++
	names := s.sc.Find(b)
	dec := json.NewDecoder(bytes.NewReader(b))
	for {
		t, err := dec.Token()
		if err != nil {
			break // io.EOF, because the document is valid
		}
		if v, ok := t.(string); ok {
			names = append(names, s.sc.Find([]byte(v))...)
		}
	}
	slices.Sort(names)
	flagged := false
	s.report(&flagged, what, FindingContent, slices.Compact(names))
	return nil
}

// layer scans each entry of a layer tar: its name, its link target, its
// attributes and its content.
func (s *ImageScanner) layer(r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			// Read the rest, so that the checksum of the compression is
			// checked.
			_, err := io.CopyBuffer(io.Discard, struct{ io.Reader }{r}, s.buf)
			return err
		}
		if err != nil {
			return err
		}
		s.res.Entries++
		gpath := "/" + hdr.Name
		if len(hdr.Name) > 0 && hdr.Name[0] == '/' {
			gpath = hdr.Name
		}
		flagged := false
		s.report(&flagged, gpath, FindingName, s.sc.Find([]byte(hdr.Name)))
		s.report(&flagged, gpath, FindingLink, s.sc.Find([]byte(hdr.Linkname)))
		for _, v := range hdr.PAXRecords {
			s.report(&flagged, gpath, FindingXattr, s.sc.Find([]byte(v)))
		}
		s.stream.Reset()
		if _, err := io.CopyBuffer(struct{ io.Writer }{s.stream}, struct{ io.Reader }{tr}, s.buf); err != nil {
			return err
		}
		s.report(&flagged, gpath, FindingContent, s.stream.Finish())
	}
}

// HiddenName replaces the first name of a path that has a pattern, and the
// names after it.
const HiddenName = "(a name with secret material)"

// HidePath tells if a pattern is in the path p. It then returns the folder
// before the first name with the pattern. A path in a message must not show
// a value.
func HidePath(sc *Scanner, p string) (dir string, hidden bool) {
	if sc == nil || len(sc.Find([]byte(p))) == 0 {
		return p, false
	}
	parts := strings.Split(p, "/")
	// The first k names hold a pattern for each k from some point on, so
	// a binary search finds the first name with the pattern.
	k := sort.Search(len(parts), func(i int) bool {
		return len(sc.Find([]byte(strings.Join(parts[:i+1], "/")))) > 0
	})
	return strings.Join(parts[:k], "/"), true
}

// report records the findings of one part of an entry. flagged tells if the
// entry has a finding.
func (s *ImageScanner) report(flagged *bool, p, kind string, names []string) {
	if len(names) == 0 {
		return
	}
	if !*flagged {
		*flagged = true
		s.res.FindingFiles++
	}
	if dir, hidden := HidePath(s.sc, p); hidden {
		p = dir + "/" + HiddenName
	}
	for _, n := range names {
		if len(s.res.Findings) >= MaxFindings {
			return
		}
		s.res.Findings = append(s.res.Findings, Finding{Path: cleanPath(p), Kind: kind, Name: n})
	}
}
