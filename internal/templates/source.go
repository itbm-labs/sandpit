package templates

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
)

const (
	prefixLayout  = "oci-layout:"
	prefixArchive = "docker-archive:"
)

type sourceKind int

const (
	kindRegistry sourceKind = iota
	kindLayout
	kindArchive
)

// source is a parsed template reference.
type source struct {
	kind sourceKind
	// norm is the normalised reference, for example
	// "docker.io/library/ubuntu:latest" or "oci-layout:/path:tag".
	norm string
	ref  name.Reference
	// digest is set for a registry reference with a digest.
	digest string
	path   string
	tag    string
	// tags are the normalised RepoTags of a Docker archive. When an archive
	// has tags, the store records them and not the archive path, because
	// the archive is often a temporary file (sandpit template build).
	tags []string
}

// names returns the references that the store records for the source.
func (src source) names() []string {
	if len(src.tags) > 0 {
		return src.tags
	}
	return []string{src.norm}
}

// archiveTags reads the RepoTags of the image in a Docker archive and
// normalises them. It ignores tags that do not parse.
func archiveTags(p string) []string {
	m, err := imageref.ArchiveTags(p)
	if err != nil || len(m) != 1 {
		return nil
	}
	var out []string
	for _, t := range m[0] {
		ref, err := name.ParseReference(t)
		if err != nil {
			continue
		}
		n := normaliseRef(ref)
		if indexOf(out, n) < 0 {
			out = append(out, n)
		}
	}
	return out
}

// platform is the platform that Pull selects.
func platform() v1.Platform {
	return v1.Platform{OS: "linux", Architecture: runtime.GOARCH}
}

// parseSource parses a template reference.
func parseSource(s string) (source, error) {
	s = strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(s, prefixLayout):
		p, tag := splitLayoutTag(strings.TrimPrefix(s, prefixLayout))
		p, err := cleanAbs(p)
		if err != nil {
			return source{}, fmt.Errorf("invalid template reference %q: %w", s, err)
		}
		norm := prefixLayout + p
		if tag != "" {
			norm += ":" + tag
		}
		return source{kind: kindLayout, norm: norm, path: p, tag: tag}, nil
	case strings.HasPrefix(s, prefixArchive):
		p, err := cleanAbs(strings.TrimPrefix(s, prefixArchive))
		if err != nil {
			return source{}, fmt.Errorf("invalid template reference %q: %w", s, err)
		}
		return source{kind: kindArchive, norm: prefixArchive + p, path: p}, nil
	}
	if s == "" {
		return source{}, errors.New("empty template reference")
	}
	ref, err := name.ParseReference(s)
	if err != nil {
		return source{}, fmt.Errorf("invalid template reference %q: %w", s, err)
	}
	src := source{kind: kindRegistry, ref: ref, norm: normaliseRef(ref)}
	if d, ok := ref.(name.Digest); ok {
		src.digest = d.DigestStr()
	}
	return src, nil
}

// pin returns src with the image that has the digest digest in the place of
// the image that its tag names. The name of src stays the same. An empty
// digest changes nothing.
func (src source) pin(digest string) (source, error) {
	if digest == "" {
		return src, nil
	}
	if src.kind != kindRegistry || src.digest != "" {
		return source{}, fmt.Errorf("templates: %q must be a registry reference with no digest, because it has the pinned digest %q", src.norm, digest)
	}
	if h, err := v1.NewHash(digest); err != nil || !validHash(h) {
		return source{}, fmt.Errorf("templates: the pinned digest %q of %s is not valid", digest, src.norm)
	}
	src.ref, src.digest = src.ref.Context().Digest(digest), digest
	return src, nil
}

func normaliseSource(ref string) (string, error) {
	src, err := parseSource(ref)
	if err != nil {
		return "", err
	}
	return src.norm, nil
}

func normaliseRef(ref name.Reference) string { return imageref.FromName(ref) }

// hostOS is the system of the daemon. Tests change it.
var hostOS = runtime.GOOS

// splitLayoutTag splits "/path:tag". A colon in the last path element
// starts the tag, unless the whole string names a folder. On Windows, a
// backslash also separates the path elements, so the colon of the drive in
// C:\layouts\base does not start a tag.
func splitLayoutTag(s string) (string, string) {
	seps := "/"
	if hostOS == "windows" {
		seps = `/\`
	}
	i := strings.LastIndex(s, ":")
	if i < 0 || i < strings.LastIndexAny(s, seps) {
		return s, ""
	}
	if fi, err := os.Stat(s); err == nil && fi.IsDir() {
		return s, ""
	}
	return s[:i], s[i+1:]
}

func cleanAbs(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	if !filepath.IsAbs(p) {
		return "", errors.New("the path must be absolute")
	}
	return filepath.Clean(p), nil
}

// image resolves the source to one image for linux and the host
// architecture. opts are the options of the registry calls.
func (src source) image(opts ...remote.Option) (v1.Image, error) {
	switch src.kind {
	case kindLayout:
		return layoutImage(src.path, src.tag)
	case kindArchive:
		img, err := tarball.ImageFromPath(src.path, nil)
		if err != nil {
			return nil, fmt.Errorf("read Docker archive: %w", err)
		}
		return img, nil
	default:
		desc, err := remote.Get(src.ref, append(opts, remote.WithPlatform(platform()))...)
		var te *transport.Error
		if errors.As(err, &te) && te.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %w", ErrNoImage, err)
		}
		if err != nil {
			return nil, err
		}
		// The digest of a reference names an image, or an index with an
		// image for each platform, as "docker pull" shows it. The index
		// names each image by its digest, so the check of the index is
		// also a check of the image.
		if src.digest != "" && src.digest != desc.Digest.String() {
			return nil, fmt.Errorf("the manifest has digest %s", desc.Digest)
		}
		return desc.Image()
	}
}

// layoutImage selects an image in an OCI image layout: the index entry
// whose ref.name annotation is tag, or the only entry.
func layoutImage(p, tag string) (v1.Image, error) {
	lp, err := layout.FromPath(p)
	if err != nil {
		return nil, fmt.Errorf("read OCI layout: %w", err)
	}
	ii, err := lp.ImageIndex()
	if err != nil {
		return nil, fmt.Errorf("read OCI layout: %w", err)
	}
	im, err := ii.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("read OCI layout: %w", err)
	}
	var cands []v1.Descriptor
	var tags []string
	for _, d := range im.Manifests {
		rn := d.Annotations[annotationRefName]
		if rn != "" {
			tags = append(tags, rn)
		}
		if tag == "" || rn == tag || strings.HasSuffix(rn, ":"+tag) {
			cands = append(cands, d)
		}
	}
	switch {
	case len(cands) == 0 && tag != "":
		return nil, fmt.Errorf("OCI layout %s has no image with tag %q (tags: %s)", p, tag, strings.Join(tags, ", "))
	case len(cands) == 0:
		return nil, fmt.Errorf("OCI layout %s has no images", p)
	case len(cands) > 1:
		if d, ok := pickPlatform(cands); ok {
			return descriptorImage(ii, d, 0)
		}
		if tag == "" {
			return nil, fmt.Errorf("OCI layout %s has %d images: add a tag, for example oci-layout:%s:<tag> (tags: %s)", p, len(cands), p, strings.Join(tags, ", "))
		}
		return nil, fmt.Errorf("OCI layout %s has %d images with tag %q", p, len(cands), tag)
	}
	return descriptorImage(ii, cands[0], 0)
}

// descriptorImage returns the image of a descriptor in an index. For an
// index, it selects the platform.
func descriptorImage(ii v1.ImageIndex, d v1.Descriptor, depth int) (v1.Image, error) {
	switch {
	case d.MediaType.IsImage():
		return ii.Image(d.Digest)
	case d.MediaType.IsIndex():
		if depth > 4 {
			return nil, errors.New("image indexes are nested too deeply")
		}
		child, err := ii.ImageIndex(d.Digest)
		if err != nil {
			return nil, err
		}
		im, err := child.IndexManifest()
		if err != nil {
			return nil, err
		}
		c, ok := pickPlatform(im.Manifests)
		if !ok {
			return nil, fmt.Errorf("no image for %s in the index", platform())
		}
		return descriptorImage(child, c, depth+1)
	default:
		return nil, fmt.Errorf("unsupported manifest media type %q", d.MediaType)
	}
}

// pickPlatform returns the first descriptor for linux and the host
// architecture.
func pickPlatform(ds []v1.Descriptor) (v1.Descriptor, bool) {
	want := platform()
	for _, d := range ds {
		if d.Platform != nil && d.Platform.Satisfies(want) {
			return d, true
		}
	}
	return v1.Descriptor{}, false
}
