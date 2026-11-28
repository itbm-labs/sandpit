// Package templates pulls and keeps template images.
//
// A template is a normal OCI image. The daemon pulls it on the host with
// go-containerregistry and the host Docker credential helpers. The store
// keeps the image layers in an OCI layout and an unpacked root file system
// for each image digest. All sandboxes of a template share the unpacked root
// file system read-only. GC removes the templates that no sandbox uses, and
// PruneDangling removes the templates that lost their last reference and
// that no sandbox uses.
//
// OCI labels of a template give the agent start command, the services whose
// placeholders the agent needs, and the default network rules:
//
//	io.sandpit.agent.name      = "claude"
//	io.sandpit.agent.command   = ["claude", "--dangerously-skip-permissions"]   (JSON)
//	io.sandpit.agent.services  = ["anthropic", "github"]                        (JSON)
//	io.sandpit.agent.rules     = ["api.anthropic.com:443"]                      (JSON host patterns)
//	io.sandpit.agent.env       = {"DISABLE_AUTOUPDATER": "1"}                   (JSON)
//	io.sandpit.template.version = "1"
package templates

import (
	"context"
	"errors"
	"time"
)

// Labels.
const (
	LabelAgentName     = "io.sandpit.agent.name"
	LabelAgentCommand  = "io.sandpit.agent.command"
	LabelAgentServices = "io.sandpit.agent.services"
	LabelAgentRules    = "io.sandpit.agent.rules"
	LabelAgentEnv      = "io.sandpit.agent.env"
	LabelVersion       = "io.sandpit.template.version"
)

// ErrNotFound is returned for an unknown template.
var ErrNotFound = errors.New("template not found")

// ErrInUse is returned when a sandbox uses the template.
var ErrInUse = errors.New("template is in use")

// ImageConfig is the part of the OCI image config that Sandpit uses.
type ImageConfig struct {
	User       string            `json:"user,omitempty"`
	Workdir    string            `json:"workdir,omitempty"`
	Env        []string          `json:"env,omitempty"`
	Entrypoint []string          `json:"entrypoint,omitempty"`
	Cmd        []string          `json:"cmd,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

// Template is a pulled template.
type Template struct {
	// ID is the first 12 hex digits of the digest.
	ID string `json:"id"`
	// Ref is the reference that the user pulled, for example
	// "ghcr.io/sandpit/claude-code:1".
	Ref string `json:"ref"`
	// Refs are all references that point to this digest.
	Refs []string `json:"refs,omitempty"`
	// Digest is the manifest digest, "sha256:...".
	Digest string `json:"digest"`
	// SizeBytes is the disk space of the unpacked root file system.
	SizeBytes int64       `json:"size_bytes"`
	PulledAt  time.Time   `json:"pulled_at"`
	Config    ImageConfig `json:"config"`
	// RootfsDir is the unpacked root file system.
	RootfsDir string `json:"rootfs_dir"`
}

// Unpacker unpacks layer blobs into a folder. backend.Driver satisfies it.
// The store calls it once for each root file system, with all layers in
// order, so that the limits of one call apply to the whole image.
type Unpacker interface {
	UnpackLayers(ctx context.Context, layers []string, dst string) error
}

// TreeRemover is an optional interface of an Unpacker. The store uses it
// to remove an unpacked root file system when it cannot remove the files
// itself, for example when the files belong to subordinate IDs.
type TreeRemover interface {
	RemoveTree(ctx context.Context, dir string) error
}

// Store keeps templates in a folder. It is safe for concurrent use.
type Store struct{ impl *store }

// Open opens or makes the store in dir.
//
// The store folder has "index.json" (the templates), "layout" (an OCI image
// layout with all blobs) and "rootfs/<digest hex>" (the unpacked root file
// systems). Open removes unfinished files of an earlier process. It drops a
// template whose root file system is missing.
func Open(dir string, u Unpacker) (*Store, error) { return open(dir, u) }

// SetInUse sets the function that tells if a sandbox uses a digest. Pull
// uses it when a reference moves to a new digest: Pull removes the old
// template if it has no other reference and no sandbox uses it. Else the
// old template stays, with no reference, until GC or PruneDangling. inUse
// must not call the Store.
func (s *Store) SetInUse(inUse func(digest string) bool) { s.impl.setInUse(inUse) }

// NormaliseRef returns the normalised form of a template reference, for
// example "docker.io/library/ubuntu:latest" for "ubuntu", and
// "oci-layout:/clean/path:tag" for an OCI layout. Pull and Get use this
// form.
func NormaliseRef(ref string) (string, error) { return normaliseSource(ref) }

// Pull pulls ref and unpacks it, unless the digest is already in the store.
// ref is an image reference (the default registry is docker.io, the default
// tag is latest), "oci-layout:/path[:tag]" or "docker-archive:/path.tar". It
// pulls for linux and the host architecture. progress gets short status
// lines; it can be nil.
//
// A registry pull uses the host Docker credential helpers. A path must be
// absolute. In an OCI layout, the tag selects the index entry with that
// org.opencontainers.image.ref.name annotation; with no tag, the layout
// must have one entry. A Docker archive must hold one image; when the
// image has RepoTags, the store records the tags as the references, not the
// archive path. The store checks the size and the digest of each
// blob, unpacks into a temporary folder and renames it when it is complete.
// Concurrent pulls of one reference share one pull; the pull stops when the
// contexts of all callers end. When the reference pointed to another
// digest, it moves to the new template.
func (s *Store) Pull(ctx context.Context, ref string, progress func(string)) (*Template, error) {
	return s.impl.pull(ctx, ref, progress)
}

// Get finds a template by ID, digest (with or without "sha256:") or
// reference. A reference with a digest finds the template of that digest.
func (s *Store) Get(key string) (*Template, error) { return s.impl.get(key) }

// Acquire finds a template as Get does and holds it until release runs:
// Remove, GC, PruneDangling and a pull that moves its reference keep it,
// also when inUse does not report it. A create holds it from the time that
// it picks the template until its sandbox records the digest, because
// inUse does not know the sandbox before. Acquire waits while a removal
// checks or deletes the template, and then finds it again. release can
// run more than once.
func (s *Store) Acquire(ctx context.Context, key string) (t *Template, release func(), err error) {
	return s.impl.acquire(ctx, key)
}

// List returns all templates, newest first.
func (s *Store) List() []*Template { return s.impl.list() }

// Remove removes a template by ID, digest or reference. inUse tells if a
// sandbox uses a digest; it can be nil.
//
// When key is one of several references of a template, Remove removes only
// that reference. Otherwise it removes the template, its root file system
// and the blobs that no other template uses, or returns ErrInUse when inUse
// reports the digest or a create holds it (Acquire).
func (s *Store) Remove(key string, inUse func(digest string) bool) error {
	return s.impl.remove(key, inUse)
}

// GC removes the templates whose digest no sandbox uses, and blobs that no
// template uses. It returns the freed bytes. A nil inUse means that no
// sandbox uses a template. GC also removes unfinished root file systems.
func (s *Store) GC(inUse func(digest string) bool) (int64, error) { return s.impl.gc(inUse) }

// PruneDangling removes the templates that have no reference and whose
// digest no sandbox uses, and the blobs that no template uses. It returns
// the freed bytes. A nil inUse means that no sandbox uses a template.
//
// A template loses its last reference when its tag moves to a new digest
// while a sandbox uses the old one. Unlike GC, PruneDangling keeps the
// templates that have a reference, also when no sandbox uses them. inUse
// must not call the Store.
func (s *Store) PruneDangling(inUse func(digest string) bool) (int64, error) {
	return s.impl.pruneDangling(inUse)
}

// Usage returns the bytes that the store uses: the layout blobs and the
// root file systems.
func (s *Store) Usage() int64 { return s.impl.usage() }
