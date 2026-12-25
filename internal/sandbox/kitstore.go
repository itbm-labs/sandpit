package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// Kits on the host.
//
// The template store keeps the kits (templates.Store.PullKit). A kit pull
// is a host operation of the kind OpKitPull, so that CancelOperation can
// stop it. A sandbox uses a kit when its template is the kit, or when its
// template is an image that the store made from kits that include the kit
// (templates.Store.KitUsers). RemoveKit refuses such a kit.

// KitInfo is a kit and its use. The text of Template.Kit comes from the
// kit, so it is untrusted.
type KitInfo struct {
	*templates.Template
	// InUse tells that a sandbox uses the kit.
	InUse bool
}

// KitInspectRequest is the input of InspectKit.
type KitInspectRequest struct {
	// Kits are the kit references and their arguments, the workload kit
	// first. The arguments can be private: no error repeats them.
	Kits []kits.RefArgs
	// RejectCapabilities are the optional capability types to turn off,
	// in short or full form.
	RejectCapabilities []string
	// Agent is the built-in agent that takes the place of the workload kit
	// when no kit is one. Empty means the shell.
	Agent string
	// Remote reads a kit that is not on the host from its registry or its
	// OCI layout, and stores nothing. Without it, such a kit gives
	// CodeNotFound.
	Remote bool
}

// KitInspection is the result of InspectKit. The text comes partly from
// the kits, so it is untrusted: show it only as escaped text.
type KitInspection struct {
	// Kits are the kits of the request, in the order of the request. A
	// kit that is not on the host has no PulledAt.
	Kits []KitInfo
	// Capabilities are the capability requests of the kits and the
	// decision about each one (kits.Plan).
	Capabilities []kits.PlanCapability
	// Surface is the permission surface of the selected requests.
	Surface spec.Surface
	// Widenings are the entries of Surface that the stored grant does not
	// cover. Without a grant, each entry is a widening.
	Widenings []kits.Widening
	// Unsupported are the required capability types that this daemon
	// does not support, in short form. A create with these kits fails.
	// The inspection then has no surface and no widenings, and the
	// capabilities come from the published descriptors, with no decision.
	Unsupported []string
	// Warnings are advisory findings, cleaned.
	Warnings []string
}

// kitGrantSource gives the surface that the user approved before for a
// composition. The grant store of the manager provides it with a method
// of *manager. When *manager has no such method, an inspection has no
// grant, so that each entry of the surface is a widening.
type kitGrantSource interface {
	kitGrantSurface(c *kits.Composition) (*spec.Surface, error)
}

// Kits returns the kits on the host, newest first, and their use.
func (m *Manager) Kits() []KitInfo { return m.impl.kits() }

// PullKit starts an operation of the kind OpKitPull that pulls the kit
// ref into the template store. ref is a registry reference or
// "oci-layout:PATH[:TAG]" on the host; a kit folder is refused, because
// the CLI builds it first. The caller checks the scope of the client. The
// operation fails with the reason ReasonKitInvalid or ReasonKitTooLarge
// for a kit that is not valid or too large, and it can be cancelled.
func (m *Manager) PullKit(ctx context.Context, ref string) (*Operation, error) {
	return m.impl.pullKit(ctx, ref)
}

// InspectKit composes the kits of req as a create does, and compares the
// permission surface with the stored grant. It makes no sandbox, stores
// no kit and stores no grant. A kit that is not on the host gives
// CodeNotFound, unless req.Remote is set. A required capability type
// that this daemon does not support is not an error: the inspection lists
// it in Unsupported.
func (m *Manager) InspectKit(ctx context.Context, req KitInspectRequest) (*KitInspection, error) {
	return m.impl.inspectKit(ctx, req)
}

// RemoveKit removes a kit by ID, digest or reference, as RemoveTemplate
// does for a template. It gives CodeNotFound for a key that names no kit,
// and CodeConflict while a sandbox uses the kit.
func (m *Manager) RemoveKit(key string) error { return m.impl.removeKit(key) }

// kitSource returns a source of the kits in the template store, for a
// composition that does not close its source, for example the composition
// of a stored grant. A kit that is not in the store gives an error that
// wraps templates.ErrNotFound, except an OCI layout on the host, which
// the source reads from its folder. It returns nil when the manager has
// no template store.
func (m *manager) kitSource() kits.Source {
	if m.tpl == nil {
		return nil
	}
	return storeKitSource{tpl: m.tpl}
}

// storeKitSource is a kits.Source that keeps the lease of a stored kit
// only while Stored runs. A removal of the kit while the composition
// reads its blobs then gives an error in the composition, and no lease
// stays when the caller does not close the source.
type storeKitSource struct {
	tpl *templates.Store
}

func (s storeKitSource) Stored(ctx context.Context, ref string) (*kits.Stored, error) {
	src := s.tpl.KitSource(templates.KitSourceOptions{})
	defer src.Close()
	st, err := src.Stored(ctx, ref)
	if errors.Is(err, templates.ErrNotFound) && strings.HasPrefix(ref, kits.PrefixLayout) {
		return kits.NewLayoutSource().Stored(ctx, ref)
	}
	return st, err
}

func (m *manager) kits() []KitInfo {
	if m.tpl == nil {
		return []KitInfo{}
	}
	list := m.tpl.Kits()
	used := m.usedDigests()
	out := make([]KitInfo, 0, len(list))
	for _, t := range list {
		out = append(out, KitInfo{Template: t, InUse: m.kitUsed(t, used)})
	}
	return out
}

// usedDigests returns the template digests of the sandboxes.
func (m *manager) usedDigests() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	used := map[string]bool{}
	for _, e := range m.byID {
		if !e.gone && e.sb.Template.Digest != "" {
			used[e.sb.Template.Digest] = true
		}
	}
	return used
}

// kitUsed tells whether a sandbox uses the kit t: used holds the template
// digests of the sandboxes.
func (m *manager) kitUsed(t *templates.Template, used map[string]bool) bool {
	if used[t.Digest] {
		return true
	}
	for _, d := range m.tpl.KitUsers(t) {
		if used[d] {
			return true
		}
	}
	return false
}

// kitUserNames returns the names of the sandboxes that use the kit t,
// sorted.
func (m *manager) kitUserNames(t *templates.Template) []string {
	digests := map[string]bool{t.Digest: true}
	for _, d := range m.tpl.KitUsers(t) {
		digests[d] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, e := range m.byID {
		if !e.gone && digests[e.sb.Template.Digest] {
			names = append(names, e.sb.Name)
		}
	}
	sort.Strings(names)
	return names
}

func (m *manager) pullKit(_ context.Context, ref string) (*Operation, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if strings.TrimSpace(ref) == "" {
		return nil, errInvalid("Give a kit reference, for example docker.io/acme/kit:1.", "no kit reference")
	}
	r, err := kits.ParseRef(ref)
	if err != nil {
		return nil, kitError(err, CodeInvalid, "")
	}
	if r.Kind == kits.RefDir {
		return nil, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
			Message: fmt.Sprintf("the kit %s is a folder", quoteKey(r.Raw)),
			Hint:    "Build the kit first with: sandpit kit build " + cleanText(r.Raw, 256)}
	}
	norm := r.Image
	return m.runHostOp(OpKitPull, norm, func(ctx context.Context, op *Operation) error {
		pctx, cancel := context.WithTimeout(ctx, m.pullTimeout)
		defer cancel()
		_, err := m.tpl.PullKit(pctx, norm, m.progress(op.ID, ""))
		if err == nil {
			return nil
		}
		if ctx.Err() == nil && errors.Is(pctx.Err(), context.DeadlineExceeded) {
			return newError(CodeUnavailable, "Check the network and the registry, then try again: sandpit kit pull "+norm,
				"the pull of the kit %s did not finish in %s", norm, m.pullTimeout)
		}
		if ctx.Err() != nil {
			// runOp reports a cancel.
			return err
		}
		return kitError(err, CodeUnavailable, norm)
	})
}

func (m *manager) removeKit(key string) error {
	if m.tpl == nil {
		return newError(CodeUnavailable, "", "the template store is not available")
	}
	if strings.TrimSpace(key) == "" {
		return errInvalid("Give a kit ID, digest or reference.", "no kit")
	}
	t, err := m.tpl.FindKit(key)
	if err != nil {
		return kitNotFound(key)
	}
	users := m.tpl.KitUsers(t)
	inUse := func(d string) bool {
		if m.digestInUse(d) {
			return true
		}
		for _, u := range users {
			if m.digestInUse(u) {
				return true
			}
		}
		return false
	}
	err = m.tpl.RemoveKit(key, inUse)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, templates.ErrNotFound):
		return kitNotFound(key)
	case errors.Is(err, templates.ErrInUse):
		hint := "Remove the sandboxes that use it first."
		if names := m.kitUserNames(t); len(names) > 0 {
			hint = "Remove the sandboxes that use it first: sandpit rm " + strings.Join(names, " ")
		}
		return newError(CodeConflict, hint, "the kit %s is in use", quoteKey(key))
	}
	return asError(err, CodeInternal)
}

func kitNotFound(key string) *Error {
	return newError(CodeNotFound, "List the kits with: sandpit kit ls", "no kit %s", quoteKey(key))
}

// kitError maps an error of the kit store or of package kits to an
// *Error. ref is the kit reference for the hints, or "". A kit that is not
// on the host gives CodeNotFound. A registry answer 404 gives
// CodeNotFound, and 401 or 403 gives CodeForbidden. A *kits.Error gives
// CodeInvalid with its reason. Other errors get the code fallback. The
// message is cleaned; package kits keeps argument values out of its
// errors.
func kitError(err error, fallback, ref string) error {
	if err == nil {
		return nil
	}
	var xerr *Error
	if errors.As(err, &xerr) {
		return xerr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return asError(err, CodeUnavailable)
	}
	msg := cleanText(err.Error(), maxErrText)
	pullHint := "Pull the kit first: sandpit kit pull REF"
	checkHint := "Check the reference and the network."
	if ref != "" {
		pullHint = "Pull the kit first: sandpit kit pull " + cleanText(ref, 256)
		checkHint = "Check the reference and the network, then try: sandpit kit pull " + cleanText(ref, 256)
	}
	loginHint := "Log in to the registry with the Docker credential helper of the host, then try again."
	if up := upstreamHint(err); up != "" {
		checkHint, loginHint = up, up
	}
	var te *transport.Error
	var ke *kits.Error
	switch {
	case errors.Is(err, templates.ErrNotFound):
		return &Error{Code: CodeNotFound, Message: msg, Hint: pullHint}
	case errors.As(err, &te) && te.StatusCode == 404, errors.Is(err, fs.ErrNotExist):
		return &Error{Code: CodeNotFound, Message: msg, Hint: checkHint}
	case errors.As(err, &te) && (te.StatusCode == 401 || te.StatusCode == 403):
		return &Error{Code: CodeForbidden, Message: msg, Hint: loginHint}
	case errors.As(err, &te):
		return &Error{Code: CodeUnavailable, Message: msg, Hint: checkHint}
	case errors.As(err, &ke) && ke.Reason != "":
		return &Error{Code: CodeInvalid, Message: msg, Reason: ke.Reason}
	}
	return &Error{Code: fallback, Message: msg, Hint: checkHint}
}

func (m *manager) inspectKit(ctx context.Context, req KitInspectRequest) (*KitInspection, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	norm, err := kits.NormaliseRefArgs(req.Kits)
	if err != nil {
		return nil, kitError(err, CodeInvalid, "")
	}
	sel, err := kits.NewSelector(req.RejectCapabilities)
	if err != nil {
		return nil, kitError(err, CodeInvalid, "")
	}
	ctx, cancel := context.WithTimeout(ctx, m.pullTimeout)
	defer cancel()
	src := m.tpl.KitSource(templates.KitSourceOptions{Remote: req.Remote})
	defer src.Close()
	rec := &recordingSource{src: src, got: map[string]*kits.Stored{}}

	refs, from, xerr := m.planAgentBase(ctx, norm, rec, req.Agent)
	if xerr != nil {
		return nil, xerr
	}
	wl, _ := kits.PeekWorkload(ctx, norm, rec)
	c, err := kits.Compose(ctx, refs, kits.ComposeOptions{Source: from, Selector: sel, Env: kitPlanEnv(sel, wl)})
	if err != nil {
		if types, ok := unsupportedTypes(err); ok {
			return m.unsupportedInspection(norm, rec, types), nil
		}
		return nil, kitError(err, CodeUnavailable, firstMissing(norm, rec))
	}
	var grant *spec.Surface
	if g, ok := any(m).(kitGrantSource); ok {
		if grant, err = g.kitGrantSurface(c); err != nil {
			return nil, kitError(err, CodeInternal, "")
		}
	}
	plan, err := kits.NewPlan(kits.PlanInput{Composition: c, Grant: grant, Published: rec.published()})
	if err != nil {
		if types, ok := unsupportedTypes(err); ok {
			return m.unsupportedInspection(norm, rec, types), nil
		}
		return nil, kitError(err, CodeInternal, "")
	}
	return &KitInspection{
		Kits:         m.inspectedKits(norm, rec),
		Capabilities: plan.Capabilities,
		Surface:      plan.Surface,
		Widenings:    plan.Widenings,
		Warnings:     plan.Warnings,
	}, nil
}

// unsupportedTypes returns the capability types of an error with the
// reason kits.ReasonCapabilityUnsupported, in short form.
func unsupportedTypes(err error) ([]string, bool) {
	var ke *kits.Error
	if !errors.As(err, &ke) || ke.Reason != kits.ReasonCapabilityUnsupported {
		return nil, false
	}
	out := make([]string, 0, len(ke.Types))
	for _, t := range ke.Types {
		out = append(out, cleanText(kits.ShortType(t), 256))
	}
	slices.Sort(out)
	return slices.Compact(out), true
}

// firstMissing returns the first reference of refs that the source did not
// give, for the hint of an error, or "".
func firstMissing(refs []kits.RefArgs, rec *recordingSource) string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, r := range refs {
		if rec.got[r.Ref] == nil {
			return r.Ref
		}
	}
	return ""
}

// unsupportedInspection is the inspection of kits that need a capability
// type that this daemon does not support. The capabilities come from the
// published descriptors.
func (m *manager) unsupportedInspection(refs []kits.RefArgs, rec *recordingSource, types []string) *KitInspection {
	ins := &KitInspection{Kits: m.inspectedKits(refs, rec), Unsupported: types}
	published := rec.published()
	for _, r := range refs {
		raw := published[r.Ref]
		if raw == nil {
			continue
		}
		d, err := spec.Decode(raw)
		if err != nil {
			continue
		}
		ins.Capabilities = append(ins.Capabilities, publishedCapabilities(r.Ref, d.Capabilities, "", false)...)
	}
	ins.Warnings = []string{fmt.Sprintf("the kits need capability types that this daemon does not support: %s", strings.Join(types, ", "))}
	return ins
}

// maxInspectCapabilities is the largest number of capabilities of an
// inspection that the published descriptors give.
const maxInspectCapabilities = 4096

// publishedCapabilities lists the capability requests of a published
// descriptor, with the members of groups.
func publishedCapabilities(ref string, caps []spec.Capability, group string, groupOptional bool) []kits.PlanCapability {
	var out []kits.PlanCapability
	for _, c := range caps {
		if len(out) >= maxInspectCapabilities {
			break
		}
		if c.Group != nil {
			out = append(out, publishedCapabilities(ref, c.Group.Capabilities, cleanText(c.Group.Name, 256), c.Group.Optional)...)
			continue
		}
		optional := c.Optional
		if group != "" {
			optional = groupOptional
		}
		out = append(out, kits.PlanCapability{
			Type:        cleanText(kits.ShortType(c.Type), 256),
			Name:        cleanText(c.Name, 256),
			Description: cleanText(c.Description, 1024),
			Kit:         ref,
			Group:       group,
			Optional:    optional,
			Claimed:     kits.IsClaimed(c.Type),
		})
	}
	return out
}

// inspectedKits returns the kits of an inspection, in the order of refs.
// It uses the record of the store when the store has the kit.
func (m *manager) inspectedKits(refs []kits.RefArgs, rec *recordingSource) []KitInfo {
	used := m.usedDigests()
	out := make([]KitInfo, 0, len(refs))
	for _, r := range refs {
		rec.mu.Lock()
		st := rec.got[r.Ref]
		rec.mu.Unlock()
		if st == nil {
			continue
		}
		info, err := templates.KitInfoOf(st.Index, st.Manifest)
		if err != nil {
			continue
		}
		md := digest.FromBytes(st.Manifest)
		t := &templates.Template{ID: md.Encoded()[:12], Ref: r.Ref, Digest: md.String(), Kit: info}
		if st.Index != nil {
			info.Indexes = map[string]string{r.Ref: st.Digest.String()}
		}
		if have, err := m.tpl.FindKit(md.String()); err == nil {
			t.PulledAt, t.Refs = have.PulledAt, have.Refs
		}
		out = append(out, KitInfo{Template: t, InUse: m.kitUsed(t, used)})
	}
	return out
}

// recordingSource is a kits.Source that keeps each kit that it gives, so
// that an inspection can show the kits and pass the published descriptors
// to kits.NewPlan.
type recordingSource struct {
	src kits.Source

	mu  sync.Mutex
	got map[string]*kits.Stored // by normalised reference
}

func (r *recordingSource) Stored(ctx context.Context, ref string) (*kits.Stored, error) {
	st, err := r.src.Stored(ctx, ref)
	if err == nil && st != nil {
		cp := *st
		cp.Blob = nil
		r.mu.Lock()
		r.got[ref] = &cp
		r.mu.Unlock()
	}
	return st, err
}

// published returns the descriptor annotation of each kit, by reference:
// the annotation of the image index first, as the loader reads it. A kit
// whose data is not valid has no entry; the loader refuses it.
func (r *recordingSource) published() map[string][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string][]byte, len(r.got))
	for ref, st := range r.got {
		if raw := descriptorOf(st); len(raw) > 0 && len(raw) <= kits.MaxDescriptorBytes {
			out[ref] = raw
		}
	}
	return out
}

// descriptorOf returns the descriptor annotation of a stored kit.
func descriptorOf(st *kits.Stored) []byte {
	if len(st.Index) > 0 && len(st.Index) <= kits.MaxManifestBytes {
		var idx ocispec.Index
		if json.Unmarshal(st.Index, &idx) == nil {
			if raw := idx.Annotations[spec.AnnotationDescriptor]; raw != "" {
				return []byte(raw)
			}
		}
	}
	if len(st.Manifest) == 0 || len(st.Manifest) > kits.MaxManifestBytes {
		return nil
	}
	var m ocispec.Manifest
	if json.Unmarshal(st.Manifest, &m) != nil {
		return nil
	}
	return []byte(m.Annotations[spec.AnnotationDescriptor])
}
