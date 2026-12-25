package templates

import (
	"io"
	"os"
	"slices"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// The methods in this file give the images of the store to the builder
// sandboxes in the form of a registry (mirror.LocalImages). So a build that
// starts from a template of the host downloads nothing.

// LocalManifest returns the manifest of a template by its tag or its digest.
// registry and repo are the names of go-containerregistry, for example
// "index.docker.io" and "library/alpine". The template must have a reference
// in this repository, also for a digest. Kits and the images made from kits
// are not templates.
func (s *Store) LocalManifest(registry, repo, ref string) (digest, mediaType string, body []byte, ok bool) {
	return s.impl.localManifest(registry, repo, ref)
}

// LocalBlob opens the config or a layer of a template that has a reference
// in this repository. The caller closes the reader.
func (s *Store) LocalBlob(registry, repo, digest string) (r io.ReadSeekCloser, size int64, ok bool) {
	return s.impl.localBlob(registry, repo, digest)
}

// localRecords returns the digest and the media type of each template that
// has a reference in the repository. ref is a tag, or "" for each
// reference.
func (s *store) localRecords(registry, repo, ref string) (digests, types []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.recs {
		if r.Kit != nil || s.claims[r.Digest] != nil {
			continue
		}
		if slices.ContainsFunc(r.Refs, func(s string) bool {
			n, err := name.ParseReference(s)
			if err != nil || n.Context().RegistryStr() != registry || n.Context().RepositoryStr() != repo {
				return false
			}
			t, tag := n.(name.Tag)
			return ref == "" || tag && t.TagStr() == ref
		}) {
			digests, types = append(digests, r.Digest), append(types, r.MediaType)
		}
	}
	return digests, types
}

func (s *store) localManifest(registry, repo, ref string) (string, string, []byte, bool) {
	tag := ref
	if _, isDigest := parseDigest(ref); isDigest {
		tag = ""
	}
	digests, mts := s.localRecords(registry, repo, tag)
	for i, d := range digests {
		if tag == "" && d != ref {
			continue
		}
		h, err := v1.NewHash(d)
		if err != nil {
			continue
		}
		b, err := s.readBlobVerified(h, maxManifestSize)
		if err != nil {
			continue
		}
		mt := mts[i]
		if mt == "" {
			mf, err := s.readManifest(h)
			if err != nil {
				continue
			}
			mt = string(mf.MediaType)
		}
		return d, mt, b, true
	}
	return "", "", nil, false
}

func (s *store) localBlob(registry, repo, digest string) (io.ReadSeekCloser, int64, bool) {
	want, err := v1.NewHash(digest)
	if err != nil || !validHash(want) {
		return nil, 0, false
	}
	digests, _ := s.localRecords(registry, repo, "")
	for _, d := range digests {
		h, err := v1.NewHash(d)
		if err != nil {
			continue
		}
		mf, err := s.readManifest(h)
		if err != nil {
			continue
		}
		for _, l := range append([]v1.Descriptor{mf.Config}, mf.Layers...) {
			if l.Digest != want {
				continue
			}
			p, err := s.blobPath(want)
			if err != nil {
				return nil, 0, false
			}
			// An open file stays readable when a removal deletes it.
			f, err := os.Open(p)
			if err != nil {
				return nil, 0, false
			}
			if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() != l.Size {
				f.Close()
				return nil, 0, false
			}
			return f, l.Size, true
		}
	}
	return nil, 0, false
}
