// Package templates pulls and keeps template images.
//
// A template is a normal OCI image. The daemon pulls it on the host with
// go-containerregistry and the host Docker credential helpers. The store
// keeps the image layers in an OCI layout and an unpacked root file system
// for each image digest. All sandboxes of a template share the unpacked root
// file system read-only. GC removes the templates that no sandbox uses.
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
	Digest    string      `json:"digest"`
	SizeBytes int64       `json:"size_bytes"`
	PulledAt  time.Time   `json:"pulled_at"`
	Config    ImageConfig `json:"config"`
	// RootfsDir is the unpacked root file system.
	RootfsDir string `json:"rootfs_dir"`
}

// Unpacker unpacks layer blobs into a folder. backend.Driver satisfies it.
type Unpacker interface {
	UnpackLayers(ctx context.Context, layers []string, dst string) error
}

// Store keeps templates in a folder. It is safe for concurrent use.
type Store struct{ impl *store }

// Open opens or makes the store in dir.
func Open(dir string, u Unpacker) (*Store, error) { return open(dir, u) }

// Pull pulls ref and unpacks it, unless the digest is already in the store.
// ref is an image reference (the default registry is docker.io, the default
// tag is latest), "oci-layout:/path[:tag]" or "docker-archive:/path.tar". It
// pulls for linux and the host architecture. progress gets short status
// lines; it can be nil.
func (s *Store) Pull(ctx context.Context, ref string, progress func(string)) (*Template, error) {
	return s.impl.pull(ctx, ref, progress)
}

// Get finds a template by ID, digest or reference.
func (s *Store) Get(key string) (*Template, error) { return s.impl.get(key) }

// List returns all templates, newest first.
func (s *Store) List() []*Template { return s.impl.list() }

// Remove removes a template by ID, digest or reference. inUse tells if a
// sandbox uses a digest.
func (s *Store) Remove(key string, inUse func(digest string) bool) error {
	return s.impl.remove(key, inUse)
}

// GC removes the templates whose digest no sandbox uses, and blobs that no
// template uses. It returns the freed bytes.
func (s *Store) GC(inUse func(digest string) bool) (int64, error) { return s.impl.gc(inUse) }

// Usage returns the bytes that the store uses.
func (s *Store) Usage() int64 { return s.impl.usage() }
