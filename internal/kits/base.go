package kits

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/fetch"
	"github.com/docker/sandbox-kit-spec/v3/resolve"
	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// Agent bases.
//
// Each composition needs one workload kit (Kit Specification). A built-in
// agent of Sandpit, or an agent file of the user, is a template, not a kit. When a user gives only mixin
// kits, the agent takes the place of the workload kit: Sandpit writes a
// workload descriptor for the template of the agent (AgentManifest), and
// puts it in the composition with the reference AgentRef. The descriptor
// asks for no capability, because the agent keeps its own network rules,
// credentials and settings. It provides the name of the agent, so that a
// mixin with "requires: [claude]" finds it.

// AgentRepository is the repository of the references of the agent bases.
// The host name can never resolve, so no registry can supply one.
const AgentRepository = "sandpit.invalid/agent"

// agentTag is the tag of each agent base. The digest in the lock tells the
// templates apart.
const agentTag = "base"

// agentName is the form of the name of an agent.
var agentName = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// agentVersionForm is the form of a version that a kit can provide.
var agentVersionForm = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+){0,2}$`)

// AgentRef returns the normalised kit reference of the agent base of the
// agent.
func AgentRef(agent string) string { return AgentRepository + "/" + agent + ":" + agentTag }

// IsAgentRef tells if the normalised reference ref names an agent base. A
// user cannot give such a reference.
func IsAgentRef(ref string) bool { return strings.HasPrefix(ref, AgentRepository+"/") }

// AgentOf returns the agent of the first agent base of refs, or "".
func AgentOf(refs []RefArgs) string {
	for _, r := range refs {
		if name, ok := strings.CutPrefix(r.Ref, AgentRepository+"/"); ok {
			return strings.TrimSuffix(name, ":"+agentTag)
		}
	}
	return ""
}

// UserRefs returns refs without the agent base.
func UserRefs(refs []RefArgs) []RefArgs {
	return slices.DeleteFunc(slices.Clone(refs), func(r RefArgs) bool { return IsAgentRef(r.Ref) })
}

// AgentManifest returns the image manifest raw of the template of an agent
// with the descriptor of a workload kit. version is the version of the
// agent, or "". also are other names that the agent provides: an agent file
// of the user that extends a built-in agent works with the mixins for that
// agent.
func AgentManifest(raw []byte, agent, version string, also ...string) ([]byte, error) {
	if !agentName.MatchString(agent) {
		return nil, errorf(ReasonInvalid, "the agent name %q is not valid for a kit", agent)
	}
	if len(raw) > MaxManifestBytes {
		return nil, errorf(ReasonTooLarge, "the manifest of the template of %s is larger than %d bytes", agent, MaxManifestBytes)
	}
	var m ocispec.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errorf(ReasonInvalid, "the manifest of the template of %s is not valid JSON", agent)
	}
	if !agentVersionForm.MatchString(version) {
		// A published kit must give a version.
		version = "0"
	}
	provides := []string{agent + "@" + version}
	for _, n := range also {
		if n != agent && agentName.MatchString(n) {
			provides = append(provides, n+"@"+version)
		}
	}
	d, err := json.Marshal(spec.Descriptor{
		SchemaVersion: spec.SchemaVersion,
		Kind:          spec.KindWorkload,
		DisplayName:   "Sandpit agent " + agent,
		Provides:      provides,
	})
	if err != nil {
		return nil, errorf(ReasonInvalid, "cannot encode the descriptor of the agent %s", agent)
	}
	// The other annotations are about the template, not about the kit.
	m.Annotations = map[string]string{spec.AnnotationDescriptor: string(d)}
	m.ArtifactType, m.Subject = "", nil
	out, err := json.Marshal(m)
	if err != nil {
		return nil, errorf(ReasonInvalid, "cannot encode the manifest of the agent %s", agent)
	}
	return out, nil
}

// PlanBase returns an agent base with no template: an image with a PATH
// and one layer that nobody can read. Use it to show or to grant the
// permissions of mixin kits before the template of the agent is on the
// host, or to check a kit state. version and also are as in AgentManifest.
func PlanBase(agent, version, arch string, also ...string) (*Stored, error) {
	layer := digest.FromString("sandpit agent base")
	config, err := json.Marshal(ocispec.Image{
		Platform: ocispec.Platform{OS: "linux", Architecture: arch},
		Config:   ocispec.ImageConfig{Env: []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}},
		RootFS:   ocispec.RootFS{Type: "layers", DiffIDs: []digest.Digest{layer}},
	})
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig, Digest: digest.FromBytes(config), Size: int64(len(config))},
		Layers:    []ocispec.Descriptor{{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: layer}},
	})
	if err != nil {
		return nil, err
	}
	manifest, err := AgentManifest(raw, agent, version, also...)
	if err != nil {
		return nil, err
	}
	return &Stored{
		Digest: digest.FromBytes(manifest), Manifest: manifest, Image: AgentRef(agent),
		Blob: oneBlob(digest.FromBytes(config), config),
	}, nil
}

// oneBlob returns a blob source with the one blob data.
func oneBlob(d digest.Digest, data []byte) func(context.Context, digest.Digest) (io.ReadCloser, error) {
	return func(_ context.Context, want digest.Digest) (io.ReadCloser, error) {
		if want != d {
			return nil, fmt.Errorf("the plan of the agent base has no blob %s", want)
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	}
}

// WithBase returns a source that gives st for the reference ref, and the
// kits of src for each other reference.
func WithBase(src Source, ref string, st *Stored) Source {
	return baseSource{src: src, ref: ref, st: st}
}

type baseSource struct {
	src Source
	ref string
	st  *Stored
}

func (b baseSource) Stored(ctx context.Context, ref string) (*Stored, error) {
	if ref == b.ref {
		cp := *b.st
		return &cp, nil
	}
	if b.src == nil {
		return nil, errorf(ReasonInvalid, "no source of kits")
	}
	st, err := b.src.Stored(ctx, ref)
	if err == nil && st != nil && st.Blob == nil {
		if bs, ok := b.src.(BlobSource); ok {
			cp := *st
			cp.Blob = bs.Blob
			st = &cp
		}
	}
	return st, err
}

// OnlyMixins tells if no kit of refs is a workload kit. It reads only the
// manifests and the configurations of the kits.
func OnlyMixins(ctx context.Context, refs []RefArgs, src Source) (bool, error) {
	load := newLoader(src, &budget{})
	for _, r := range refs {
		k, err := load(ctx, r.Ref)
		if err != nil {
			return false, err
		}
		d, err := spec.Decode(k.Descriptor)
		if err != nil {
			return false, errorf(ReasonInvalid, "kit %q: the descriptor is not valid", r.Ref)
		}
		if d.Kind == spec.KindWorkload {
			return false, nil
		}
	}
	return true, nil
}

// layerValidator checks the layers of all kits except the agent base. The
// template store checked the layers of the base when it unpacked them, and
// a mixin can replace a file of the template: the base is an image of
// Sandpit or of the user, not a kit of another publisher.
func layerValidator() fetch.LayerValidator {
	check := fetch.LayerValidatorWithLimits(Inventory)
	return func(ctx context.Context, kits []*resolve.Unit, loaded map[string]*fetch.LoadedKit, report func(fetch.Progress)) error {
		for _, u := range kits {
			if k := loaded[u.Reference]; k != nil && IsAgentRef(u.Reference) {
				base := *k
				base.Manifest.Layers, base.Config.RootFS.DiffIDs = nil, nil
				loaded = maps.Clone(loaded)
				loaded[u.Reference] = &base
			}
		}
		return check(ctx, kits, loaded, report)
	}
}
