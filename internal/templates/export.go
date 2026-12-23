package templates

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// The names of the files of an OCI image layout that ExportBlobs gives.
const (
	exportLayoutFile = "oci-layout"
	exportIndexFile  = "index.json"
	exportBlobDir    = "blobs/sha256"
)

// exportLayout is the content of the file oci-layout.
var exportLayout = []byte(`{"imageLayoutVersion":"1.0.0"}`)

// Blob is one file of the OCI image layout of a template, for ExportBlobs.
type Blob struct {
	// Name is the name of the file in the layout: "oci-layout",
	// "index.json" or "blobs/sha256/<64 hex digits>".
	Name string
	// Size is the length of the file in bytes.
	Size int64
	// Open opens the file. The reader gives exactly Size bytes, and then
	// io.EOF. It stops with an error when the context of ExportBlobs ends.
	// Close the reader after use. Open is valid only until the call of
	// fn returns.
	Open func() (io.ReadCloser, error)
}

// ExportBlobs gives fn the files of an OCI image layout with the image of
// the template key, one at a time, in this order: oci-layout, index.json,
// the manifest blob, the config blob and the layer blobs. index.json has
// one entry: the manifest of the template. Each blob comes once. key is an
// ID, a digest or a reference, as for Get.
//
// ExportBlobs holds the template (as Acquire does) until it returns, so
// that no removal deletes a blob while fn reads it. It checks the manifest
// and the config against their digests, and the length of each blob file.
// The receiver of the layout must check the digest of each blob, because
// ExportBlobs does not read the layer blobs. An error of fn stops
// ExportBlobs and is returned as it is.
func (s *Store) ExportBlobs(ctx context.Context, key string, fn func(Blob) error) error {
	t, release, err := s.Acquire(ctx, key)
	if err != nil {
		return err
	}
	defer release()
	st := s.impl
	st.mu.Lock()
	r, _, err := st.findLocked(t.Digest)
	var mediaType string
	if err == nil {
		mediaType = r.MediaType
	}
	st.mu.Unlock()
	if err != nil {
		return err
	}
	h, err := v1.NewHash(t.Digest)
	if err != nil || !validHash(h) {
		return fmt.Errorf("the template %s has the digest %q, which is not valid", t.ID, t.Digest)
	}
	mf, err := st.readManifest(h)
	if err != nil {
		return fmt.Errorf("template %s: %w", t.ID, err)
	}
	if _, err := st.readConfig(mf.Config); err != nil {
		return fmt.Errorf("template %s: %w", t.ID, err)
	}
	mp, err := st.blobPath(h)
	if err != nil {
		return err
	}
	fi, err := os.Stat(mp)
	if err != nil {
		return fmt.Errorf("template %s: the manifest blob: %w", t.ID, err)
	}
	if mediaType == "" {
		mediaType = string(mf.MediaType)
	}
	if mediaType == "" {
		mediaType = string(types.OCIManifestSchema1)
	}
	index, err := json.Marshal(v1.IndexManifest{
		SchemaVersion: 2,
		MediaType:     types.OCIImageIndex,
		Manifests:     []v1.Descriptor{{MediaType: types.MediaType(mediaType), Digest: h, Size: fi.Size()}},
	})
	if err != nil {
		return err
	}
	if err := fn(memBlob(ctx, exportLayoutFile, exportLayout)); err != nil {
		return err
	}
	if err := fn(memBlob(ctx, exportIndexFile, index)); err != nil {
		return err
	}
	descs := append([]v1.Descriptor{{Digest: h, Size: fi.Size()}, mf.Config}, mf.Layers...)
	seen := map[v1.Hash]bool{}
	for _, d := range descs {
		if seen[d.Digest] {
			continue
		}
		seen[d.Digest] = true
		b, err := st.exportBlob(ctx, d)
		if err != nil {
			return fmt.Errorf("template %s: %w", t.ID, err)
		}
		if err := fn(b); err != nil {
			return err
		}
	}
	return nil
}

// exportBlob returns the Blob of a blob of the layout, after a check of
// the length of its file.
func (s *store) exportBlob(ctx context.Context, d v1.Descriptor) (Blob, error) {
	p, err := s.blobPath(d.Digest)
	if err != nil {
		return Blob{}, err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return Blob{}, fmt.Errorf("the blob %s: %w; pull the template again", d.Digest, err)
	}
	if !fi.Mode().IsRegular() {
		return Blob{}, fmt.Errorf("the blob %s is not a regular file", d.Digest)
	}
	if d.Size < 0 || fi.Size() != d.Size {
		return Blob{}, fmt.Errorf("the blob %s has %d bytes, but its descriptor tells %d; pull the template again", d.Digest, fi.Size(), d.Size)
	}
	size := d.Size
	return Blob{
		Name: path.Join(exportBlobDir, d.Digest.Hex),
		Size: size,
		Open: func() (io.ReadCloser, error) {
			f, err := os.Open(p)
			if err != nil {
				return nil, err
			}
			fi, err := f.Stat()
			if err != nil {
				f.Close()
				return nil, err
			}
			if !fi.Mode().IsRegular() || fi.Size() != size {
				f.Close()
				return nil, fmt.Errorf("the blob %s changed", d.Digest)
			}
			return &blobReader{r: ctxReader{ctx: ctx, r: io.LimitReader(f, size)}, c: f}, nil
		},
	}, nil
}

// memBlob returns a Blob with the content data.
func memBlob(ctx context.Context, name string, data []byte) Blob {
	return Blob{
		Name: name,
		Size: int64(len(data)),
		Open: func() (io.ReadCloser, error) {
			return &blobReader{r: ctxReader{ctx: ctx, r: bytes.NewReader(data)}}, nil
		},
	}
}

// blobReader is the reader of Blob.Open.
type blobReader struct {
	r io.Reader
	c io.Closer
}

func (b *blobReader) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *blobReader) Close() error {
	if b.c == nil {
		return nil
	}
	return b.c.Close()
}
