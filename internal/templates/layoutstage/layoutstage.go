// Package layoutstage writes an OCI image layout from untrusted data into a
// staging folder and checks it.
//
// A template import and a sandbox move get an OCI image layout as a stream
// of files from a client or from another daemon. The daemon treats these
// files as untrusted. The Stager accepts only these regular files:
//
//	oci-layout
//	index.json
//	blobs/sha256/<64 lower-case hex digits>
//
// It refuses all other names, so a name cannot contain "..", cannot be
// absolute and cannot be a link. It writes each file through an os.Root of
// the staging folder, with O_EXCL, so a file never replaces another file
// and never follows a link. It calculates the SHA-256 digest of each blob
// while it writes the blob, and it refuses a blob whose digest is not the
// digest in its name. It applies limits to the number of files, to the
// bytes of all files and to the size of index.json.
//
// Finish checks the layout: the layout version, index.json, the digest and
// the size of each manifest, index, config and layer that index.json
// refers to, also through nested indexes, and the media type of each
// manifest and index. It removes the blobs that no
// descriptor refers to. It returns the digest of the selected image in
// index.json. After Finish, the store can pull the folder with an
// "oci-layout:" reference.
//
// The Stager never removes the staging folder. The caller removes it after
// an error and after the pull.
package layoutstage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The names of the files of an OCI image layout.
const (
	// LayoutFile is the file with the version of the layout.
	LayoutFile = "oci-layout"
	// IndexFile is the image index of the layout.
	IndexFile = "index.json"
	// BlobPrefix is the start of the name of each blob.
	BlobPrefix = "blobs/sha256/"
)

// Limits.
const (
	// DefaultMaxFiles is the default and the largest value of
	// Options.MaxFiles.
	DefaultMaxFiles = 4096
	// DefaultMaxBytes is the default and the largest value of
	// Options.MaxBytes: 64 GiB.
	DefaultMaxBytes int64 = 64 << 30
	// MaxIndex is the largest index.json: 1 MiB.
	MaxIndex = 1 << 20
	// MaxLayoutFile is the largest oci-layout file.
	MaxLayoutFile = 4 << 10
	// MaxManifestBlob is the largest manifest or index blob that Finish
	// reads: 4 MiB.
	MaxManifestBlob = 4 << 20
	// MaxDepth is the largest number of nested indexes under index.json.
	MaxDepth = 4
)

// layoutVersion is the only layout version that the Stager accepts.
const layoutVersion = "1.0.0"

var (
	// ErrInvalid tells that the files are not a valid OCI image layout,
	// for example because a name is not allowed or a digest is wrong.
	ErrInvalid = errors.New("the data is not a valid OCI image layout")
	// ErrLimit tells that the layout is larger than a limit.
	ErrLimit = errors.New("the OCI image layout is larger than the limit")
	// errClosed tells that the Stager is closed.
	errClosed = errors.New("layoutstage: the stager is closed")
)

// Options are the options of a Stager.
type Options struct {
	// MaxFiles limits the number of files. Zero or less, or more than
	// DefaultMaxFiles, means DefaultMaxFiles.
	MaxFiles int
	// MaxBytes limits the bytes of all files together. Zero or less, or
	// more than DefaultMaxBytes, means DefaultMaxBytes.
	MaxBytes int64
	// Tag selects the image in index.json: the entry whose annotation
	// "org.opencontainers.image.ref.name" is Tag or ends with ":" and Tag.
	// When Tag is empty, index.json must have exactly one entry.
	Tag string
}

// Stager writes the files of an OCI image layout into a staging folder. It
// is not safe for concurrent use.
type Stager struct {
	root     *os.Root
	maxFiles int
	maxBytes int64
	tag      string
	// files holds the size of each file that Add wrote.
	files  map[string]int64
	total  int64
	closed bool
}

// NewStager returns a Stager that writes into the folder dir. The folder
// must exist and be empty.
func NewStager(dir string, o Options) (*Stager, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("layoutstage: open the staging folder: %w", err)
	}
	d, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, fmt.Errorf("layoutstage: open the staging folder: %w", err)
	}
	names, err := d.Readdirnames(1)
	d.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		root.Close()
		return nil, fmt.Errorf("layoutstage: read the staging folder: %w", err)
	}
	if len(names) > 0 {
		root.Close()
		return nil, errors.New("layoutstage: the staging folder is not empty")
	}
	s := &Stager{
		root:     root,
		maxFiles: o.MaxFiles,
		maxBytes: o.MaxBytes,
		tag:      o.Tag,
		files:    map[string]int64{},
	}
	if s.maxFiles <= 0 || s.maxFiles > DefaultMaxFiles {
		s.maxFiles = DefaultMaxFiles
	}
	if s.maxBytes <= 0 || s.maxBytes > DefaultMaxBytes {
		s.maxBytes = DefaultMaxBytes
	}
	return s, nil
}

// CheckName tells if name is the name of a file that a Stager accepts:
// LayoutFile, IndexFile, or BlobPrefix and 64 lower-case hex digits. The
// error matches ErrInvalid.
func CheckName(name string) error {
	switch name {
	case LayoutFile, IndexFile:
		return nil
	}
	if h, ok := strings.CutPrefix(name, BlobPrefix); ok && isHex64(h) {
		return nil
	}
	return fmt.Errorf("%w: the file %s is not allowed in a layout", ErrInvalid, quote(name))
}

// isHex64 tells if s has exactly 64 lower-case hex digits.
func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Add writes the file name with exactly size bytes from r. It checks the
// name and the limits before it writes. For a blob, it checks the SHA-256
// digest of the data against the name. After an error, the Stager can
// still take other files, but the caller usually stops and removes the
// staging folder. A read error of r is returned as it is, wrapped.
func (s *Stager) Add(name string, size int64, r io.Reader) error {
	if s.closed {
		return errClosed
	}
	if err := CheckName(name); err != nil {
		return err
	}
	if size < 0 {
		return fmt.Errorf("%w: the file %s has a negative size", ErrInvalid, name)
	}
	if _, ok := s.files[name]; ok {
		return fmt.Errorf("%w: the layout has the file %s two times", ErrInvalid, name)
	}
	if len(s.files) >= s.maxFiles {
		return fmt.Errorf("the layout has more than %d files: %w", s.maxFiles, ErrLimit)
	}
	if size > s.maxBytes-s.total {
		return fmt.Errorf("the layout has more than %d bytes: %w", s.maxBytes, ErrLimit)
	}
	switch {
	case name == IndexFile && size > MaxIndex:
		return fmt.Errorf("%s has more than %d bytes: %w", IndexFile, MaxIndex, ErrLimit)
	case name == LayoutFile && size > MaxLayoutFile:
		return fmt.Errorf("%s has more than %d bytes: %w", LayoutFile, MaxLayoutFile, ErrLimit)
	}
	blob, isBlob := strings.CutPrefix(name, BlobPrefix)
	if isBlob {
		if err := s.blobDirs(); err != nil {
			return err
		}
	}
	p := filepath.FromSlash(name)
	f, err := s.root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("layoutstage: create %s: %w", name, err)
	}
	h := sha256.New()
	var w io.Writer = f
	if isBlob {
		w = io.MultiWriter(f, h)
	}
	src := &readErrs{r: io.LimitReader(r, size)}
	n, err := io.Copy(w, src)
	switch cerr := f.Close(); {
	case src.err != nil:
		err = fmt.Errorf("layoutstage: read the data of %s: %w", name, src.err)
	case err != nil:
		err = fmt.Errorf("layoutstage: write %s: %w", name, err)
	case cerr != nil:
		err = fmt.Errorf("layoutstage: write %s: %w", name, cerr)
	}
	if err == nil && n != size {
		err = fmt.Errorf("%w: the data of %s ends after %d of %d bytes", ErrInvalid, name, n, size)
	}
	if err == nil && isBlob && hex.EncodeToString(h.Sum(nil)) != blob {
		err = fmt.Errorf("%w: the blob %s does not have the digest of its name", ErrInvalid, name)
	}
	if err != nil {
		_ = s.root.Remove(p)
		return err
	}
	s.files[name] = size
	s.total += size
	return nil
}

// readErrs keeps the first read error of r that is not io.EOF, so that Add
// can tell a read error from a write error.
type readErrs struct {
	r   io.Reader
	err error
}

func (e *readErrs) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && e.err == nil {
		e.err = err
	}
	return n, err
}

// blobDirs makes the folders of the blobs.
func (s *Stager) blobDirs() error {
	for _, d := range []string{"blobs", filepath.Join("blobs", "sha256")} {
		err := s.root.Mkdir(d, 0o700)
		if err == nil || errors.Is(err, fs.ErrExist) {
			continue
		}
		return fmt.Errorf("layoutstage: make the folder %s: %w", filepath.ToSlash(d), err)
	}
	return nil
}

// Finish checks the layout and returns the digest of the selected entry of
// index.json, "sha256:" and 64 hex digits. The entry is an image manifest
// or an image index. Finish also removes the blobs that no descriptor
// refers to. It closes the Stager, also after an error.
func (s *Stager) Finish() (manifestDigest string, err error) {
	if s.closed {
		return "", errClosed
	}
	defer s.Close()
	return s.check()
}

// Close releases the staging folder. It does not remove the folder or its
// files. Call Close when you do not call Finish. Close can be called more
// than one time.
func (s *Stager) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.root.Close()
}

// maxShown is the largest number of bytes of untrusted text in an error.
const maxShown = 128

// quote makes untrusted text safe for an error message: it replaces control
// characters, bidi controls and bad UTF-8 with "?", cuts the text to at
// most 128 bytes with "..." at the end, and quotes it.
func quote(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == ' ' || r == ' ' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = '?'
		}
		if b.Len()+utf8.RuneLen(r) > maxShown {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return fmt.Sprintf("%q", b.String())
}
