package templates

import (
	"context"
	"fmt"
	"io"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/opencontainers/go-digest"
)

// KitBase is a template with the parts of its image that a kit composition
// needs: a built-in agent takes the place of the workload kit
// (kits.AgentManifest).
type KitBase struct {
	Template *Template
	// Manifest is the image manifest, as raw bytes.
	Manifest []byte
	// Blob opens the configuration or a layer of the image.
	Blob func(ctx context.Context, d digest.Digest) (io.ReadCloser, error)
	// Release ends the lease on the template.
	Release func()
}

// KitBase returns the template key for a kit composition, with a lease as
// with Acquire. The caller calls Release when the composition is complete.
func (s *Store) KitBase(ctx context.Context, key string) (*KitBase, error) {
	t, release, err := s.Acquire(ctx, key)
	if err != nil {
		return nil, err
	}
	h, err := v1.NewHash(t.Digest)
	if err != nil {
		release()
		return nil, err
	}
	manifest, err := s.impl.readBlobVerified(h, maxManifestSize)
	if err != nil {
		release()
		return nil, fmt.Errorf("the template %s: read the manifest: %w", t.ID, err)
	}
	return &KitBase{Template: t, Manifest: manifest, Blob: s.impl.openKitBlob, Release: release}, nil
}
