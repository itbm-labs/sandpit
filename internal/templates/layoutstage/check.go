package layoutstage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// annotationRefName is the annotation of an index entry that holds its
// tag or reference.
const annotationRefName = "org.opencontainers.image.ref.name"

// check checks the layout and returns the digest of the selected entry of
// index.json.
func (s *Stager) check() (string, error) {
	data, err := s.readFile(LayoutFile, MaxLayoutFile)
	if err != nil {
		return "", err
	}
	var lf struct {
		Version string `json:"imageLayoutVersion"`
	}
	if err := decodeJSON(data, &lf); err != nil {
		return "", fmt.Errorf("%w: %s is not valid JSON", ErrInvalid, LayoutFile)
	}
	if lf.Version != layoutVersion {
		return "", fmt.Errorf("%w: the layout version %s is not supported; it must be %s",
			ErrInvalid, quote(lf.Version), layoutVersion)
	}
	data, err = s.readFile(IndexFile, MaxIndex)
	if err != nil {
		return "", err
	}
	var idx v1.IndexManifest
	if err := decodeJSON(data, &idx); err != nil {
		return "", fmt.Errorf("%w: %s is not a valid image index", ErrInvalid, IndexFile)
	}
	if idx.SchemaVersion != 2 {
		return "", fmt.Errorf("%w: %s has the schema version %d; it must be 2", ErrInvalid, IndexFile, idx.SchemaVersion)
	}
	if len(idx.Manifests) == 0 {
		return "", fmt.Errorf("%w: %s has no images", ErrInvalid, IndexFile)
	}
	w := walker{s: s, seen: map[string]bool{}, refs: map[string]bool{}}
	for _, d := range idx.Manifests {
		if err := w.manifest(d, 0); err != nil {
			return "", err
		}
	}
	sel, err := selectEntry(idx.Manifests, s.tag)
	if err != nil {
		return "", err
	}
	if err := s.removeUnused(w.refs); err != nil {
		return "", err
	}
	return sel.Digest.String(), nil
}

// readFile reads the file name, which Add wrote, with at most max bytes.
func (s *Stager) readFile(name string, max int64) ([]byte, error) {
	size, ok := s.files[name]
	if !ok {
		return nil, fmt.Errorf("%w: the layout has no file %s", ErrInvalid, name)
	}
	if size > max {
		return nil, fmt.Errorf("%s has more than %d bytes: %w", name, max, ErrLimit)
	}
	f, err := s.root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, fmt.Errorf("layoutstage: open %s: %w", name, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, fmt.Errorf("layoutstage: read %s: %w", name, err)
	}
	if int64(len(data)) != size {
		return nil, fmt.Errorf("layoutstage: the file %s changed in the staging folder", name)
	}
	return data, nil
}

// decodeJSON decodes one JSON value and refuses data after it.
func decodeJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the JSON value")
	}
	return nil
}

// walker checks the descriptors of a layout.
type walker struct {
	s *Stager
	// seen holds the digests of the manifests and indexes that the walker
	// checked.
	seen map[string]bool
	// refs holds the names of the blobs that a descriptor refers to.
	refs map[string]bool
}

// blob checks that the layout has the blob of d with the size of d.
func (w *walker) blob(d v1.Descriptor) (string, error) {
	if d.Digest.Algorithm != "sha256" || !isHex64(d.Digest.Hex) {
		return "", fmt.Errorf("%w: a descriptor has no valid SHA-256 digest", ErrInvalid)
	}
	name := BlobPrefix + d.Digest.Hex
	size, ok := w.s.files[name]
	if !ok {
		return "", fmt.Errorf("%w: the layout has no blob %s", ErrInvalid, d.Digest)
	}
	if d.Size != size {
		return "", fmt.Errorf("%w: the blob %s has %d bytes, but its descriptor tells %d", ErrInvalid, d.Digest, size, d.Size)
	}
	w.refs[name] = true
	return name, nil
}

// manifest checks the manifest or the index d and all blobs under it.
// depth is the number of indexes above d, under index.json.
func (w *walker) manifest(d v1.Descriptor, depth int) error {
	name, err := w.blob(d)
	if err != nil {
		return err
	}
	if w.seen[name] {
		return nil
	}
	w.seen[name] = true
	switch {
	case d.MediaType.IsIndex():
		if depth >= MaxDepth {
			return fmt.Errorf("%w: the image indexes are nested more than %d levels deep", ErrInvalid, MaxDepth)
		}
		data, err := w.s.readFile(name, MaxManifestBlob)
		if err != nil {
			return err
		}
		var im v1.IndexManifest
		if err := decodeJSON(data, &im); err != nil {
			return fmt.Errorf("%w: the index %s is not valid", ErrInvalid, d.Digest)
		}
		if err := sameMediaType(d, im.MediaType); err != nil {
			return err
		}
		for _, c := range im.Manifests {
			if err := w.manifest(c, depth+1); err != nil {
				return err
			}
		}
	case d.MediaType.IsImage():
		data, err := w.s.readFile(name, MaxManifestBlob)
		if err != nil {
			return err
		}
		var m v1.Manifest
		if err := decodeJSON(data, &m); err != nil {
			return fmt.Errorf("%w: the manifest %s is not valid", ErrInvalid, d.Digest)
		}
		if err := sameMediaType(d, m.MediaType); err != nil {
			return err
		}
		if _, err := w.blob(m.Config); err != nil {
			return err
		}
		for _, l := range m.Layers {
			if _, err := w.blob(l); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("%w: the descriptor %s has the media type %s, which is not an image manifest or an image index",
			ErrInvalid, d.Digest, quote(string(d.MediaType)))
	}
	return nil
}

// sameMediaType refuses a manifest or an index whose own media type is not
// the media type of its descriptor d. Without this check, a descriptor
// could give an image manifest as an index: Finish would then check no
// config and no layer, and remove them as unused blobs.
func sameMediaType(d v1.Descriptor, own types.MediaType) error {
	if own != "" && own != d.MediaType {
		return fmt.Errorf("%w: the blob %s has the media type %s, but its descriptor tells %s",
			ErrInvalid, d.Digest, quote(string(own)), quote(string(d.MediaType)))
	}
	return nil
}

// selectEntry selects the entry of index.json with the tag, or the only
// entry when tag is empty.
func selectEntry(ds []v1.Descriptor, tag string) (v1.Descriptor, error) {
	if tag == "" {
		if len(ds) != 1 {
			return v1.Descriptor{}, fmt.Errorf("%w: %s has %d images; give a tag to select one", ErrInvalid, IndexFile, len(ds))
		}
		return ds[0], nil
	}
	var cands []v1.Descriptor
	for _, d := range ds {
		rn := d.Annotations[annotationRefName]
		if rn != "" && (rn == tag || strings.HasSuffix(rn, ":"+tag)) {
			cands = append(cands, d)
		}
	}
	switch len(cands) {
	case 0:
		return v1.Descriptor{}, fmt.Errorf("%w: %s has no image with the tag %s", ErrInvalid, IndexFile, quote(tag))
	case 1:
		return cands[0], nil
	}
	return v1.Descriptor{}, fmt.Errorf("%w: %s has %d images with the tag %s", ErrInvalid, IndexFile, len(cands), quote(tag))
}

// removeUnused removes the blobs that are not in refs.
func (s *Stager) removeUnused(refs map[string]bool) error {
	for name, size := range s.files {
		if !strings.HasPrefix(name, BlobPrefix) || refs[name] {
			continue
		}
		if err := s.root.Remove(filepath.FromSlash(name)); err != nil {
			return fmt.Errorf("layoutstage: remove the unused blob %s: %w", name, err)
		}
		delete(s.files, name)
		s.total -= size
	}
	return nil
}
