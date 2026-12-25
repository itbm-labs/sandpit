package templates

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// maxImportRefs is the largest number of references in
// ImportOptions.Refs.
const maxImportRefs = 16

// ImportOptions are the options of Store.Import.
type ImportOptions struct {
	// Source is the image to import: "oci-layout:/path" (an OCI image
	// layout folder with one entry in its index.json) or
	// "docker-archive:/path.tar" (a Docker image archive with one image).
	// The path must be absolute. Import does not record the source as a
	// reference, so the source can be a temporary file or folder.
	Source string
	// Refs are the references that Import records for the template, for
	// example "my-template:1". Each must be a registry reference with a
	// tag or with no tag, not a digest, an OCI layout or a Docker archive.
	// Import normalises them. Import needs at least one reference and
	// accepts at most 16. When a reference points to another template, it
	// moves to the new template, as on a pull.
	Refs []string
	// Artefacts selects the artefacts of the template, as for PullWith.
	Artefacts PullOptions
}

// Import keeps the image of a local source as a template, with the
// references of o.Refs. A template import uses it: the daemon writes the
// image that a client sends into a staging folder, then imports it from
// there. progress gets short status lines; it can be nil.
//
// Import checks the image as Pull does: the size and the digest of each
// blob, the media types, the number of layers and the platform. It
// records only o.Refs. It never records the source, and it never records
// the RepoTags of a Docker archive. Unlike Pull, Import does not share
// its work with other calls, and it stops when ctx ends. When the store
// already has the digest, Import adds the references and makes only the
// artefacts that are missing.
//
// An OCI layout whose image has the kit descriptor annotation becomes a
// kit with the references of o.Refs, with the checks of PullKit, and with
// no artefacts (kitimport.go). sandpit kit build sends its kits this way.
func (s *Store) Import(ctx context.Context, o ImportOptions, progress func(string)) (*Template, error) {
	return s.impl.importImage(ctx, o, progress)
}

func (s *store) importImage(ctx context.Context, o ImportOptions, progress func(string)) (*Template, error) {
	emit := progress
	if emit == nil {
		emit = func(string) {}
	}
	if o.Artefacts.NoRootfs && o.Artefacts.Disk == nil {
		return nil, errors.New("templates: an import with no root file system needs a disk builder")
	}
	src, err := parseSource(o.Source)
	if err != nil {
		return nil, err
	}
	if src.kind == kindRegistry {
		return nil, fmt.Errorf("templates: an import needs an OCI layout or a Docker archive, not %q", src.norm)
	}
	if src.kind == kindLayout && src.tag != "" {
		return nil, fmt.Errorf("templates: the OCI layout of an import must have one image and no tag, not %q", src.norm)
	}
	names, err := importRefs(o.Refs)
	if err != nil {
		return nil, err
	}
	// The references, not the source: the source is often a staging
	// folder that goes after the import.
	src.tags = names
	shown := names[0]

	// An OCI layout with a kit descriptor is a kit (kitimport.go).
	if src.kind == kindLayout {
		if t, ok, err := s.importKit(ctx, src.path, names, emit); ok {
			return t, err
		}
	}

	emit("importing " + shown)
	img, err := src.image(s.remoteOptions(ctx)...)
	if err != nil {
		return nil, fmt.Errorf("import %s: %w", shown, err)
	}
	h, err := img.Digest()
	if err != nil {
		return nil, fmt.Errorf("import %s: %w", shown, err)
	}
	if !validHash(h) {
		return nil, fmt.Errorf("import %s: invalid manifest digest %q", shown, h.String())
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	unlock, err := s.lockDigest(ctx, h.String())
	if err != nil {
		return nil, err
	}
	t, dangling, err := s.pullDigest(ctx, src, img, h, o.Artefacts, emit)
	unlock()
	s.dropDangling(dangling)
	if err != nil {
		return nil, fmt.Errorf("import %s: %w", shown, err)
	}
	emit(fmt.Sprintf("imported %s (%s)", shown, t.ID))
	return t, nil
}

// importRefs checks the references of an import and returns them
// normalised, with no duplicates.
func importRefs(refs []string) ([]string, error) {
	if len(refs) == 0 {
		return nil, errors.New("templates: an import needs a reference")
	}
	if len(refs) > maxImportRefs {
		return nil, fmt.Errorf("templates: an import can record at most %d references, not %d", maxImportRefs, len(refs))
	}
	var out []string
	for _, r := range refs {
		r = strings.TrimSpace(r)
		src, err := parseSource(r)
		if err != nil {
			return nil, err
		}
		if src.kind != kindRegistry || src.digest != "" {
			return nil, fmt.Errorf("templates: the reference of an import must be a registry reference with no digest, not %q", r)
		}
		if indexOf(out, src.norm) < 0 {
			out = append(out, src.norm)
		}
	}
	return out, nil
}
