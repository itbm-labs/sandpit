// Package imageref normalises image references and reads the tags of a
// Docker image archive. It has no part of the template store, so that the
// CLI can check an archive before an import.
package imageref

import (
	"io"
	"os"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// FromName returns the normalised form of a parsed image reference, for
// example "docker.io/library/ubuntu:latest" for "ubuntu".
func FromName(ref name.Reference) string {
	reg := ref.Context().RegistryStr()
	if reg == name.DefaultRegistry {
		reg = "docker.io"
	}
	repo := reg + "/" + ref.Context().RepositoryStr()
	if d, ok := ref.(name.Digest); ok {
		return repo + "@" + d.DigestStr()
	}
	return repo + ":" + ref.Identifier()
}

// Normalise parses an image reference and returns its normalised form.
func Normalise(s string) (string, error) {
	ref, err := name.ParseReference(s)
	if err != nil {
		return "", err
	}
	return FromName(ref), nil
}

// ArchiveTags returns the RepoTags of each image in the Docker image
// archive p, as the archive has them. The template store reads the
// archive with the same parser.
func ArchiveTags(p string) ([][]string, error) {
	m, err := tarball.LoadManifest(func() (io.ReadCloser, error) { return os.Open(p) })
	if err != nil {
		return nil, err
	}
	out := make([][]string, len(m))
	for i, d := range m {
		out[i] = d.RepoTags
	}
	return out, nil
}
