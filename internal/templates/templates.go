// Package templates pulls and keeps template images.
//
// A template is a normal OCI image. The daemon pulls it on the host with
// go-containerregistry and the host Docker credential helpers. The store
// keeps the image layers in an OCI layout. For each image digest it also
// keeps one or two artefacts:
//
//   - An unpacked root file system. The gVisor backend uses it. Pull makes
//     it, and EnsureRootfs makes it later for a template that has none.
//   - A base disk: a read-only ext4 image file. The microVM backends use
//     it. EnsureDisk makes it with a DiskBuilder, only when a caller asks
//     for it.
//
// Templates with the same lower layers share them in both artefacts, so
// that an agent template on a base image needs only the time and the space
// of its own layer (layers.go and diskparts.go).
//
// All sandboxes of a template share its artefacts read-only. GC removes the
// templates that no sandbox uses, and PruneDangling removes the templates
// that lost their last reference and that no sandbox uses. Both remove all
// artefacts of a template, but not the parts that another template has.
//
// Commit makes a new template from a template in the store and one more
// layer, for a template save. Package savelayer checks that layer first.
// The new image keeps the layers, the config and the labels of the base
// template. The labels never come from the layer.
//
// OCI labels of a template give the agent start command, the services whose
// placeholders the agent needs, and the default network rules:
//
//	io.sandpit.agent.name      = "claude"
//	io.sandpit.agent.version   = "2.1.332"
//	io.sandpit.agent.command   = ["claude", "--dangerously-skip-permissions"]   (JSON)
//	io.sandpit.agent.services  = ["anthropic", "github"]                        (JSON)
//	io.sandpit.agent.rules     = ["api.anthropic.com:443"]                      (JSON host patterns)
//	io.sandpit.agent.env       = {"DISABLE_AUTOUPDATER": "1"}                   (JSON)
//	io.sandpit.template.version = "1"
//
// A saved template also has these labels:
//
//	org.opencontainers.image.base.digest = "sha256:..."                         (the base template)
//	org.opencontainers.image.base.name   = "docker.io/library/ubuntu:24.04"     (the base template)
//	io.sandpit.save.exclude    = ["~/.cache", "/opt/data"]                      (JSON, optional)
package templates

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/registrymap"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
)

// Labels.
const (
	LabelAgentName     = "io.sandpit.agent.name"
	LabelAgentVersion  = "io.sandpit.agent.version"
	LabelAgentCommand  = "io.sandpit.agent.command"
	LabelAgentServices = "io.sandpit.agent.services"
	LabelAgentRules    = "io.sandpit.agent.rules"
	LabelAgentEnv      = "io.sandpit.agent.env"
	LabelVersion       = "io.sandpit.template.version"
)

// AgentVersion returns the version of the agent from the labels of a
// template. An image can have any text in its labels: a text that cannot be
// a version gives an empty result.
func AgentVersion(labels map[string]string) string {
	v := labels[LabelAgentVersion]
	if len(v) > 64 || strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return ""
	}
	return v
}

// ErrNotFound is returned for an unknown template.
var ErrNotFound = errors.New("template not found")

// ErrNoImage is returned when the registry answers that it does not have
// the image of a reference.
var ErrNoImage = errors.New("the registry does not have this image")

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
	// "ghcr.io/itbm-labs/sandpit/base:1".
	Ref string `json:"ref"`
	// Refs are all references that point to this digest.
	Refs []string `json:"refs,omitempty"`
	// Digest is the manifest digest, "sha256:...".
	Digest string `json:"digest"`
	// SizeBytes is the disk space of the unpacked root file system. It is
	// zero when the template has no unpacked root file system.
	SizeBytes int64       `json:"size_bytes"`
	PulledAt  time.Time   `json:"pulled_at"`
	Config    ImageConfig `json:"config"`
	// RootfsDir is the unpacked root file system. It is empty when the
	// store has no unpacked root file system for the template (see
	// PullOptions.NoRootfs and EnsureRootfs).
	RootfsDir string `json:"rootfs_dir"`
	// RootfsDirs are the folders of a root file system that shares its
	// layers with other templates, the lowest first. Each folder has only
	// what its layers change, in the format of the layers of overlayfs. A
	// template can have both RootfsDir and RootfsDirs. Rootfs returns the
	// folders to use.
	RootfsDirs []string `json:"rootfs_dirs,omitempty"`
	// BaseDisk is the base disk of the microVM backends: an ext4 image
	// file with mode 0444. It is empty when the store has no base disk for
	// the template (see EnsureDisk).
	BaseDisk string `json:"base_disk,omitempty"`
	// LayersDisk is a second disk with the format of BaseDisk, for a
	// template that shares its base disk with other templates: BaseDisk has
	// only the lower layers, and LayersDisk has what the other layers
	// change. It is empty when BaseDisk has all the layers (see
	// EnsureOneDisk).
	LayersDisk string `json:"layers_disk,omitempty"`
	// BaseDiskBytes is the disk space of the disks of the template: the
	// allocated blocks of the sparse files, not their length. It is zero
	// when the template has no base disk.
	BaseDiskBytes int64 `json:"base_disk_bytes,omitempty"`
	// Kit is set for a kit (PullKit) and for an image that
	// CommitAssembled made from kits. It is nil for a template.
	Kit *KitInfo `json:"kit,omitempty"`
	// SignedBy are the IDs of the keys (package signing) whose signatures of
	// the image the pulls checked (Store.SetSignatureCheck). It is empty when
	// no rule asked for a signature.
	SignedBy []string `json:"signed_by,omitempty"`
}

// Rootfs returns the folders of the unpacked root file system, the lowest
// first: the one folder with all the layers, or the folders of RootfsDirs.
// It is empty when the store has no unpacked root file system for the
// template.
func (t *Template) Rootfs() []string {
	if t.RootfsDir != "" {
		return []string{t.RootfsDir}
	}
	return slices.Clone(t.RootfsDirs)
}

// hasArtefact reports whether a sandbox can start from the template: it has
// a root file system or a base disk.
func (t *Template) hasArtefact() bool {
	return t.RootfsDir != "" || len(t.RootfsDirs) > 0 || t.BaseDisk != ""
}

// hasRootfs reports whether the folders of the unpacked root file system
// exist. With one, it must be one folder.
func (t *Template) hasRootfs(one bool) bool {
	if isDir(t.RootfsDir) {
		return true
	}
	if one || len(t.RootfsDirs) == 0 {
		return false
	}
	for _, d := range t.RootfsDirs {
		if !isDir(d) {
			return false
		}
	}
	return true
}

// hasDisk reports whether the base disk exists, and the layers disk when the
// template has one. With one, the base disk must have all the layers.
func (t *Template) hasDisk(one bool) bool {
	if t.LayersDisk != "" && (one || !isDiskFile(t.LayersDisk)) {
		return false
	}
	return isDiskFile(t.BaseDisk)
}

// Unpacker unpacks layer blobs into a folder. backend.Driver satisfies it.
// The store calls it once for each root file system, with all layers in
// order, so that the limits of one call apply to the whole image.
type Unpacker interface {
	UnpackLayers(ctx context.Context, layers []string, dst string) error
}

// StackUnpacker is an optional interface of an Unpacker. With it, the
// templates share the unpacked root file systems of their lower layers. The
// gVisor driver implements it.
type StackUnpacker interface {
	// UnpackStack unpacks the layers of an image into folders, each above
	// the ones before it, the lowest first. A folder with no layers is
	// complete, and UnpackStack must not change it. The other folders are
	// empty. work is an empty folder on the same file system for the use
	// of UnpackStack; the store removes it. When the host cannot do it,
	// the error matches unpack.ErrNoStack, and the store calls
	// UnpackLayers instead.
	UnpackStack(ctx context.Context, folders []unpack.Folder, work string) error
}

// TreeRemover is an optional interface of an Unpacker. The store uses it
// to remove an unpacked root file system when it cannot remove the files
// itself, for example when the files belong to subordinate IDs.
type TreeRemover interface {
	RemoveTree(ctx context.Context, dir string) error
}

// Layer is one layer blob of a template image. The store gives the layers
// to a DiskBuilder.
type Layer struct {
	// Path is the blob file in the store. The builder must only read it.
	Path string
	// Digest is the digest of the blob, "sha256:...".
	Digest string
	// MediaType is the OCI media type of the blob, for example
	// "application/vnd.oci.image.layer.v1.tar+gzip".
	MediaType string
	// Size is the length of the blob file in bytes.
	Size int64
}

// DiskBuilder makes the base disk of a template. The microVM drivers
// implement it with a builder VM, so that the host does not read the tar
// streams of the layers.
//
// The store calls BuildDisk one time for each disk, with the layers of the
// disk in order. dst is a sparse file in the folder of the base disks. Its length
// is the size of the disk: 2 GiB plus 4 times the bytes of all layer blobs
// of the template, rounded up to a full MiB. BuildDisk writes an ext4 file system
// with the files of the layers into dst. It must not change the length of
// dst, and it must not replace the file.
//
// When BuildDisk returns nil, the store syncs dst, sets mode 0444 and
// renames the file into place. When BuildDisk returns an error, the store
// removes dst. The store never mounts or reads the disk.
type DiskBuilder interface {
	BuildDisk(ctx context.Context, layers []Layer, dst string) error
}

// LayersDiskBuilder is an optional interface of a DiskBuilder. With it, the
// templates share the base disk of their lower layers. The microVM drivers
// implement it.
type LayersDiskBuilder interface {
	// BuildLayersDisk writes an ext4 file system into dst with only the
	// changes of the layers to the files of the disk base. BuildDisk or an
	// earlier version of it made base, and BuildLayersDisk must not change
	// it. The rules for dst are those of BuildDisk. A sandbox starts from
	// both disks (backend.DiskStacker).
	BuildLayersDisk(ctx context.Context, base string, layers []Layer, dst string) error
}

// PullOptions select the artefacts that PullWith makes. The zero value
// makes the unpacked root file system, as Pull does.
type PullOptions struct {
	// NoRootfs skips the unpacked root file system. PullWith then needs
	// Disk, because a template needs at least one artefact. EnsureRootfs
	// makes the root file system later.
	NoRootfs bool
	// OneFolder makes the unpacked root file system in one folder
	// (Template.RootfsDir), for a backend that cannot start a sandbox from
	// several folders. The template then does not share its layers.
	OneFolder bool
	// Disk makes the base disk with this builder, as EnsureDisk does. When
	// concurrent pulls of one reference share one pull, the builder of
	// the first pull makes the disk.
	Disk DiskBuilder
	// OneDisk makes one base disk with all the layers, as EnsureOneDisk
	// does, for a backend that cannot start a sandbox from two disks.
	OneDisk bool
	// baseLayers is the number of the lowest layers that come from the
	// base image of a derived template. Derive sets it.
	baseLayers int
	// Digest pins a registry reference with a tag: the pull gets the image
	// with this digest, whatever image the tag names, and records it with
	// the reference. It is the digest of an image, not of an index. Empty
	// means the image of the tag.
	Digest string
	// Bytes gets the bytes of the download of the layers: how many the
	// pull has, and how many it needs. The layers that the store has
	// already do not count. PullWith calls it some times each second while
	// it downloads, and with 0, 0 when the download ends. It can be nil. It
	// does not select an artefact: concurrent pulls share one pull, and
	// each caller gets the bytes. Derive tells the bytes of the base
	// image. The other functions that take PullOptions ignore it.
	Bytes func(done, total int64)
}

// Store keeps templates in a folder. It is safe for concurrent use.
type Store struct{ impl *store }

// Open opens or makes the store in dir.
//
// The store folder has "index.json" (the templates), "layout" (an OCI image
// layout with all blobs), "rootfs/<digest hex>" (the unpacked root file
// systems in one folder), "layers/<id>" (the folders of root file systems
// that templates share), "disks/<digest hex>.ext4" (the base disks with all
// the layers of a template) and "disks/<id>.ext4" (the base disks that
// templates share, and the layers disks). Open removes unfinished files of
// an earlier process, and the folders and disks that no template has. It
// drops a template that has no root file system and no base disk, but it
// keeps a kit, because a kit has only blobs.
//
// Open also gives a Store when it cannot write the index, for example on a
// full disk. OpenErr then has the error.
func Open(dir string, u Unpacker) (*Store, error) { return open(dir, u) }

// OpenErr returns the error of the index write of Open, or nil. The Store
// works, and its next change writes the index again.
func (s *Store) OpenErr() error { return s.impl.openErr }

// Wait waits for the end of the pulls and the disk builds that run, or for the
// end of ctx. A pull whose callers all left can still write to the store for a
// short time. Start no pull while Wait runs.
func (s *Store) Wait(ctx context.Context) error { return s.impl.wait(ctx) }

// SetInUse sets the function that tells if a sandbox uses a digest. Pull
// uses it when a reference moves to a new digest: Pull removes the old
// template if it has no other reference and no sandbox uses it. Else the
// old template stays, with no reference, until GC or PruneDangling. inUse
// must not call the Store.
func (s *Store) SetInUse(inUse func(digest string) bool) { s.impl.setInUse(inUse) }

// SignatureCheck looks for the signatures of an image of a registry before the
// store keeps it. ref is the normalised reference, and digest is the image that
// it gave: for a kit, it can be an image index. It returns the IDs of the keys
// that signed the image. An error stops the pull.
//
// known are the IDs of the keys whose signatures of the digest an earlier check
// found, for the base image of a derived template: when they are enough, the
// check needs no registry. A pull gives none.
type SignatureCheck func(ctx context.Context, ref, digest string, known []string) (signedBy []string, err error)

// SetSignatureCheck sets the check of the signatures for each pull of a
// template or a kit from a registry, and for the base image of Derive. Call it
// before the first pull. A pull with PullOptions.Digest has its digest from
// Sandpit and needs no signature.
func (s *Store) SetSignatureCheck(f SignatureCheck) { s.impl.checkSig = f }

// SetTransport sets the HTTP transport of the pulls of templates and kits
// from a registry. With none, a pull uses the proxy of the environment and
// the certificates of the system. Call it before the first pull.
func (s *Store) SetTransport(rt http.RoundTripper) { s.impl.transport = rt }

// SetUpstreams sets the function that gives the registries that replace
// others for the pulls of templates and kits (mirror.upstreams). A template
// keeps the name that the user gave. Call it before the first pull.
func (s *Store) SetUpstreams(f func() registrymap.Map) { s.impl.upstreams = f }

// NormaliseRef returns the normalised form of a template reference, for
// example "docker.io/library/ubuntu:latest" for "ubuntu", and
// "oci-layout:/clean/path:tag" for an OCI layout. Pull and Get use this
// form.
func NormaliseRef(ref string) (string, error) { return normaliseSource(ref) }

// Pull pulls ref and unpacks its root file system, unless the store already
// has the root file system of the digest.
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
	return s.impl.pull(ctx, ref, PullOptions{}, progress)
}

// PullWith pulls ref as Pull does, and makes the artefacts that opts
// select. With opts.NoRootfs, it does not unpack the layers on the host.
// When the store already has the digest, PullWith adds the reference and
// makes only the artefacts that are missing. Concurrent pulls of one
// reference with the same artefacts share one pull.
func (s *Store) PullWith(ctx context.Context, ref string, opts PullOptions, progress func(string)) (*Template, error) {
	return s.impl.pull(ctx, ref, opts, progress)
}

// EnsureDisk returns the template with its base disk. When the store has
// no base disk for the template, EnsureDisk makes it with b and records
// it. key is an ID, a digest or a reference, as for Get. progress gets
// short status lines; it can be nil.
//
// Concurrent calls for one template share one build. The build stops when
// the contexts of all callers end. While the build runs, the template has
// a lease, as with Acquire: Remove gives ErrInUse, and GC and
// PruneDangling keep it. EnsureDisk does not hold the template after it
// returns.
//
// When b is a LayersDiskBuilder, the template can share its base disk with
// other templates. Then it also has a layers disk (Template.LayersDisk).
func (s *Store) EnsureDisk(ctx context.Context, key string, b DiskBuilder, progress func(string)) (*Template, error) {
	return s.impl.ensureDisk(ctx, key, b, false, progress)
}

// EnsureOneDisk does what EnsureDisk does, but the base disk has all the
// layers of the template, and the template that it returns has no layers
// disk. A backend that cannot start a sandbox from two disks needs it. The
// store keeps the other disks of the template.
func (s *Store) EnsureOneDisk(ctx context.Context, key string, b DiskBuilder, progress func(string)) (*Template, error) {
	return s.impl.ensureDisk(ctx, key, b, true, progress)
}

// EnsureRootfs returns the template with its unpacked root file system.
// When the store has no root file system for the template, EnsureRootfs
// unpacks the layer blobs of the store with the Unpacker, and records the
// root file system. It does not pull. key is an ID, a digest or a
// reference, as for Get. progress gets short status lines; it can be nil.
func (s *Store) EnsureRootfs(ctx context.Context, key string, progress func(string)) (*Template, error) {
	return s.impl.ensureRootfs(ctx, key, false, progress)
}

// EnsureRootfsDir is EnsureRootfs for a backend that cannot start a sandbox
// from several folders: the root file system is one folder
// (Template.RootfsDir).
func (s *Store) EnsureRootfsDir(ctx context.Context, key string, progress func(string)) (*Template, error) {
	return s.impl.ensureRootfs(ctx, key, true, progress)
}

// Get finds a template by ID, digest (with or without "sha256:") or
// reference. A reference with a digest finds the template of that digest.
// A kit that has no root file system and no base disk is not a template:
// Get gives ErrNotFound for it, and FindKit finds it.
func (s *Store) Get(key string) (*Template, error) {
	t, err := s.impl.get(key)
	if err == nil && kitOnly(t) {
		return nil, fmt.Errorf("%w: %s is a kit", ErrNotFound, t.ID)
	}
	return t, err
}

// Acquire finds a template as Get does and holds it until release runs:
// Remove, GC, PruneDangling and a pull that moves its reference keep it,
// also when inUse does not report it. A create holds it from the time that
// it picks the template until its sandbox records the digest, because
// inUse does not know the sandbox before. Acquire waits while a removal
// checks or deletes the template, and then finds it again. release can
// run more than once. As Get, Acquire does not find a kit that has no root
// file system and no base disk.
func (s *Store) Acquire(ctx context.Context, key string) (t *Template, release func(), err error) {
	t, release, err = s.impl.acquire(ctx, key)
	if err == nil && kitOnly(t) {
		release()
		return nil, nil, fmt.Errorf("%w: %s is a kit", ErrNotFound, t.ID)
	}
	return t, release, err
}

// kitOnly reports whether t is a kit and not a template: a pulled kit with
// no root file system and no base disk. An image that CommitAssembled made
// from kits is a template for Get and Acquire, because a sandbox starts
// from it.
func kitOnly(t *Template) bool {
	return t.Kit != nil && !t.Kit.Composed && !t.hasArtefact()
}

// List returns all templates, newest first. It leaves out the kits that
// have no root file system and no base disk, and the images that
// CommitAssembled made from kits. Kits returns the kits.
func (s *Store) List() []*Template {
	all := s.impl.list()
	out := all[:0]
	for _, t := range all {
		if t.Kit != nil && (t.Kit.Composed || !t.hasArtefact()) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// Remove removes a template by ID, digest or reference. inUse tells if a
// sandbox uses a digest; it can be nil.
//
// When key is one of several references of a template, Remove removes only
// that reference. Otherwise it removes the template, its root file system,
// its base disk and the blobs that no other template uses. It returns
// ErrInUse when inUse reports the digest, a create holds it (Acquire), or
// EnsureDisk makes its base disk. As Get, Remove does not find a kit that
// has no root file system and no base disk; RemoveKit removes it.
func (s *Store) Remove(key string, inUse func(digest string) bool) error {
	s.impl.mu.Lock()
	r, _, err := s.impl.findLocked(key)
	hidden := err == nil && kitOnly(&r.Template)
	s.impl.mu.Unlock()
	if hidden {
		return fmt.Errorf("%w: %s is a kit", ErrNotFound, r.ID)
	}
	return s.impl.remove(key, inUse)
}

// GC removes the templates whose digest no sandbox uses, with their root
// file systems and base disks, and blobs that no template uses. It returns
// the freed bytes. A nil inUse means that no sandbox uses a template. GC
// also removes unfinished root file systems and base disks, and base disks
// that no template has.
func (s *Store) GC(inUse func(digest string) bool) (int64, error) { return s.impl.gc(inUse) }

// PruneDangling removes the templates that have no reference and whose
// digest no sandbox uses, with their root file systems and base disks, and
// the blobs that no template uses. It returns the freed bytes. A nil inUse
// means that no sandbox uses a template.
//
// A template loses its last reference when its tag moves to a new digest
// while a sandbox uses the old one. Unlike GC, PruneDangling keeps the
// templates that have a reference, also when no sandbox uses them. inUse
// must not call the Store.
func (s *Store) PruneDangling(inUse func(digest string) bool) (int64, error) {
	return s.impl.pruneDangling(inUse)
}

// Usage returns the bytes that the store uses: the layout blobs, the root
// file systems and the base disks.
func (s *Store) Usage() int64 { return s.impl.usage() }
