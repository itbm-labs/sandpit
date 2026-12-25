package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/docker/sandbox-kit-spec/v3/resolve"
	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Kits.
//
// A create request with kits (CreateRequest.Kits) makes a kit sandbox. The
// workload kit gives the image, and the mixin kits add to it. The create:
//
//   - checks the references, the arguments and the organisation policy
//     (kits_allowed) before the sandbox exists,
//   - pulls each kit that is not in the kit store,
//   - composes the kits (kits.Compose) with the claimed capability types,
//     less the types that the request turns off,
//   - checks the selected capability types against the organisation
//     policy (denied_kit_capabilities),
//   - compares the permission surface with the grant of the kits, and asks
//     a kit approval for a widening (approveKitsWith),
//   - records the composed image in the template store
//     (templates.Store.CommitAssembled). That image is the template of the
//     sandbox,
//   - gives the plan to the handler of each selected capability type
//     (kitHandler.Prepare), and
//   - keeps the kit state (kits.KitState) in kit.json in the data folder
//     of the sandbox.
//
// Each start restores the composition from the kit state, with no new
// selection, and runs the kit phases (kitphase.go). A restart keeps the
// lock. A recreate (Recreate) resolves the references again, asks only for
// the widenings, and makes the root disk again from the new composed
// image. The sandbox keeps its ID, its name, its workspace, its volumes and
// its Docker data.
//
// The kit state and the lock hold the argument values of the kits, which
// can be private. No log, event or error holds them. KitState gives a copy
// with the values replaced by RedactedValue.
//
// A capability type is claimed only when its handler is registered
// (registerKitHandler). Each capability package adds one file
// kit_<name>.go with an init function that registers its handler.

// kitStateFile is the file of the kit state in the data folder of a
// sandbox. It has the mode 0600, because it holds argument values.
const kitStateFile = "kit.json"

// RedactedValue replaces each argument value in the result of KitState.
const RedactedValue = "[redacted]"

// Limits of the kit options.
const (
	maxKitOptionPath = 4096
	maxOpenURLBudget = 10000
)

// Values of KitOptions.SkillsHostMode.
const (
	SkillsHostReadonly = "readonly"
	SkillsHostOff      = "off"
)

// gitIdentityOff is the value of KitOptions.GitIdentityConfig that turns
// the host Git identity off.
const gitIdentityOff = "off"

// KitOptions are the host values for some kit capability types. The
// handlers of the types read them. Each path is a host path on the daemon
// host: the API server gives a path only to a caller with the admin scope.
type KitOptions struct {
	// SSHAgentSocket is the host SSH agent socket for ssh-agent@1.
	SSHAgentSocket string `json:"ssh_agent_socket,omitempty"`
	// SSHKnownHosts is a host known_hosts file for ssh-agent@1.
	SSHKnownHosts string `json:"ssh_known_hosts,omitempty"`
	// GitIdentityConfig is the host Git configuration file for
	// git-identity@1, or "off".
	GitIdentityConfig string `json:"git_identity_config,omitempty"`
	// DockerAuthConfig is the host Docker configuration file with the
	// registry credentials for docker-auth@1.
	DockerAuthConfig string `json:"docker_auth_config,omitempty"`
	// SkillsHostMode is SkillsHostReadonly, SkillsHostOff or empty (the
	// default) for agent-skills@1.
	SkillsHostMode string `json:"skills_host_mode,omitempty"`
	// SkillsHostStore is the host folder of the skill store.
	SkillsHostStore string `json:"skills_host_store,omitempty"`
	// OpenURLIsolated keeps the URLs of open-url@1 in the sandbox.
	OpenURLIsolated bool `json:"open_url_isolated,omitempty"`
	// OpenURLBudget is the largest number of URLs that open-url@1 opens
	// on the host. 0 means the default.
	OpenURLBudget int `json:"open_url_budget,omitempty"`
	// ClipboardIsolated gives clipboard@1 a clipboard of the sandbox only.
	// Nil means the default, which is true.
	ClipboardIsolated *bool `json:"clipboard_isolated,omitempty"`
}

// clone returns a deep copy of o, or nil.
func (o *KitOptions) clone() *KitOptions {
	if o == nil {
		return nil
	}
	c := *o
	if o.ClipboardIsolated != nil {
		v := *o.ClipboardIsolated
		c.ClipboardIsolated = &v
	}
	return &c
}

// check checks the kit options. A path must be an absolute, clean host
// path. The error gives the field, not the value.
func (o *KitOptions) check() *Error {
	if o == nil {
		return nil
	}
	paths := []struct {
		name, value, off string
	}{
		{"ssh_agent_socket", o.SSHAgentSocket, ""},
		{"ssh_known_hosts", o.SSHKnownHosts, ""},
		{"git_identity_config", o.GitIdentityConfig, gitIdentityOff},
		{"docker_auth_config", o.DockerAuthConfig, ""},
		{"skills_host_store", o.SkillsHostStore, ""},
	}
	for _, p := range paths {
		if p.value == "" || p.off != "" && p.value == p.off {
			continue
		}
		if len(p.value) > maxKitOptionPath || strings.ContainsRune(p.value, 0) || !isHostAbsClean(p.value) {
			return errInvalid("Give an absolute, clean path on the daemon host.", "kit_options.%s is not an absolute, clean host path", p.name)
		}
	}
	switch o.SkillsHostMode {
	case "", SkillsHostReadonly, SkillsHostOff:
	default:
		return errInvalid("Use readonly or off.", "kit_options.skills_host_mode must be readonly or off")
	}
	if o.OpenURLBudget < 0 || o.OpenURLBudget > maxOpenURLBudget {
		return errInvalid("", "kit_options.open_url_budget must be from 0 to %d", maxOpenURLBudget)
	}
	return nil
}

// KitSummary is the kit part of a sandbox. It is set only for a sandbox
// with kits. The kit state (KitState) has the rest.
type KitSummary struct {
	// Refs are the normalised kit references, the workload kit first.
	// They have no arguments.
	Refs []string `json:"refs"`
	// Base is the template of the built-in agent under mixin kits, or nil
	// when a workload kit gives the image (kit_base.go).
	Base *KitBase `json:"base,omitempty"`
	// Phase is kits.PhaseInstall, kits.PhaseRuntime, or empty before the
	// first install.
	Phase string `json:"phase,omitempty"`
	// Options are the kit options of the sandbox, or nil.
	Options *KitOptions `json:"options,omitempty"`
}

// clone returns a deep copy of k, or nil.
func (k *KitSummary) clone() *KitSummary {
	if k == nil {
		return nil
	}
	return &KitSummary{Refs: slices.Clone(k.Refs), Base: k.Base.clone(), Phase: k.Phase, Options: k.Options.clone()}
}

// check checks a kit summary of a state file.
func (k *KitSummary) check() error {
	if k == nil {
		return nil
	}
	if len(k.Refs) == 0 || len(k.Refs) > kits.MaxKits {
		return fmt.Errorf("the kit summary has %d references", len(k.Refs))
	}
	for _, r := range k.Refs {
		if _, err := kits.ParseRef(r); err != nil {
			return errors.New("the kit summary has a reference that is not valid")
		}
	}
	switch k.Phase {
	case "", kits.PhaseInstall, kits.PhaseRuntime:
	default:
		return errors.New("the kit summary has an unknown phase")
	}
	if xerr := k.Options.check(); xerr != nil {
		return errors.New(xerr.Message)
	}
	return k.Base.check()
}

// RecreateRequest is the input of Recreate.
type RecreateRequest struct {
	// Kits are new kit references with their arguments, the workload kit
	// first. Nil means the kits of the sandbox, with their arguments.
	Kits []kits.RefArgs
	// RejectCapabilities are the optional capability types to turn off.
	// Nil keeps the types that the sandbox turned off. An empty list that
	// is not nil turns them on again.
	RejectCapabilities []string
	// KitOptions are new kit options. Nil keeps the options of the
	// sandbox.
	KitOptions *KitOptions
}

// kitHandler applies the capability types that it claims. Each method
// runs in an operation that holds the operation lock of the sandbox.
//
//   - Types returns the capability types of the handler, in short or full
//     form.
//   - Prepare applies the plan of a new sandbox, before the root disk
//     exists. An error stops the create.
//   - Started runs after the kit phases of each start (kitphase.go). An
//     error stops the sandbox.
//   - Stopped runs after each stop.
//   - Removed runs when the sandbox goes, also after a failed create.
//   - Recreate applies the plan of a recreate, before the new root disk
//     exists. st is the kit state before the recreate. An error stops the
//     recreate, and the sandbox keeps its old root disk.
//   - Recovered runs when a new daemon loads a running kit sandbox.
//
// A handler gets each call for a sandbox whose composition selects one of
// its types. A handler must never log, send in an event or put in an
// error an argument value, a credential value or a hook output.
type kitHandler interface {
	Types() []string
	Prepare(ctx context.Context, kc *kitCreate) error
	Started(ctx context.Context, e *entry) error
	Stopped(e *entry)
	Removed(e *entry)
	Recreate(ctx context.Context, kc *kitCreate, st *kits.KitState) error
	Recovered(ctx context.Context, e *entry) error
}

// kitPhaseHandler is an optional interface of a kitHandler. Phase applies
// the host part of a kit phase, for example the network rules or the
// credentials of the phase, before the guest part of the phase runs. phase
// is kits.PhaseInstall or kits.PhaseRuntime. An error stops the start.
type kitPhaseHandler interface {
	Phase(ctx context.Context, kr *kitRun, phase string) error
}

// kitCreate is the input of kitHandler.Prepare and kitHandler.Recreate.
// Do not log tr.Config or the composition: they can hold argument values.
type kitCreate struct {
	m *manager
	e *entry
	// sb is a copy of the sandbox at the start of the step.
	sb   *Sandbox
	comp *kits.Composition
	plan *kits.Plan
	tr   *kits.Translation
	opts KitOptions
	// recreate tells that the step is a recreate.
	recreate bool
	// baseDocker tells that the sandbox has the Docker Engine of a sandbox
	// with no kits, because its kits are mixins on a built-in agent.
	baseDocker bool
	// resources are the resources that the kits of a recreate give the
	// sandbox, or nil for no change. warnings are the warnings about them.
	// The recreate applies them together with the new kit state
	// (commitKitResources), so a recreate that fails before keeps the old
	// resources.
	resources *backend.Resources
	warnings  []string
}

// kitRun is the kit plan of one start of a sandbox: the composition that
// the kit state gives again, and its translation. The handlers read it in
// Started and Phase through entry.kitRun. Do not log tr.Config.
type kitRun struct {
	m  *manager
	e  *entry
	sb *Sandbox
	// state is a copy of the kit state at the start.
	state *kits.KitState
	comp  *kits.Composition
	tr    *kits.Translation
	opts  KitOptions
	// rootfs has the folders of the unpacked root file system of the
	// template on the host (templates.Template.Rootfs). It is empty when
	// the backend uses a base disk.
	rootfs []string
	// setup are the setup files of the agent (setupfiles.go) for the current
	// start.
	setup []guestproto.AgentFile
}

// registeredHandler is a kitHandler with its types in full form.
type registeredHandler struct {
	h     kitHandler
	types map[string]bool
}

// kitRegistry holds the registered kit handlers, in the order of the
// registration.
var kitRegistry struct {
	mu       sync.RWMutex
	handlers []registeredHandler
}

// registerKitHandler registers h and claims its types (kits.Claim). Call
// it from an init function. It panics when h has no type, a type that is
// not valid, or a type of another handler, because that is a programming
// error.
func registerKitHandler(h kitHandler) {
	types := h.Types()
	if len(types) == 0 {
		panic("sandbox: registerKitHandler: a handler with no capability type")
	}
	set := make(map[string]bool, len(types))
	for _, t := range types {
		full, err := kits.FullType(t)
		if err != nil {
			panic(fmt.Sprintf("sandbox: registerKitHandler: %v", err))
		}
		set[full] = true
	}
	kitRegistry.mu.Lock()
	for _, r := range kitRegistry.handlers {
		for t := range set {
			if r.types[t] {
				kitRegistry.mu.Unlock()
				panic(fmt.Sprintf("sandbox: registerKitHandler: two handlers for the type %s", t))
			}
		}
	}
	kitRegistry.handlers = append(kitRegistry.handlers, registeredHandler{h: h, types: set})
	kitRegistry.mu.Unlock()
	for t := range set {
		kits.Claim(t)
	}
}

// kitHandlersFor returns the handlers of the types in types (full form),
// in the order of the registration.
func kitHandlersFor(types map[string]bool) []kitHandler {
	kitRegistry.mu.RLock()
	defer kitRegistry.mu.RUnlock()
	var out []kitHandler
	for _, r := range kitRegistry.handlers {
		for t := range r.types {
			if types[t] {
				out = append(out, r.h)
				break
			}
		}
	}
	return out
}

// selectedTypes returns the capability types (full form) that the
// composed descriptor of c selects.
func selectedTypes(c *kits.Composition) map[string]bool {
	out := map[string]bool{}
	if c == nil || c.Descriptor == nil {
		return out
	}
	for _, n := range spec.DeclaredCapabilities(c.Descriptor.Capabilities) {
		out[n.Type] = true
	}
	return out
}

// stateTypes returns the capability types (full form) that the composed
// descriptor of a kit state selects. A descriptor that is not valid gives
// no type.
func stateTypes(st *kits.KitState) map[string]bool {
	if st == nil || len(st.Descriptor) == 0 {
		return map[string]bool{}
	}
	var d spec.Descriptor
	if err := json.Unmarshal(st.Descriptor, &d); err != nil {
		return map[string]bool{}
	}
	out := map[string]bool{}
	for _, n := range spec.DeclaredCapabilities(d.Capabilities) {
		out[n.Type] = true
	}
	return out
}

// kitRequest is the checked kit part of a create or a recreate request.
type kitRequest struct {
	refs []kits.RefArgs
	// reject are the types to turn off, in short form and sorted.
	reject []string
	opts   *KitOptions
	// base is the template of the agent for mixin kits only, or nil.
	base *kitBaseRequest
	// dockerLimited tells that the Docker Engine works only in part on the
	// backend of a create.
	dockerLimited bool
}

// checkKitRequest checks the kit part of a request: the references and
// the arguments, the organisation policy (kits_allowed), the types to turn
// off and the kit options.
func checkKitRequest(oc *orgpolicy.Constraints, refs []kits.RefArgs, reject []string, opts *KitOptions) (*kitRequest, *Error) {
	norm, err := kits.NormaliseRefArgs(refs)
	if err != nil {
		return nil, kitRequestError(err)
	}
	for _, r := range norm {
		if kits.IsAgentRef(r.Ref) {
			return nil, errAgentRef(r.Ref)
		}
	}
	if xerr := checkOrgKitRefs(oc, refRefs(norm), ""); xerr != nil {
		return nil, xerr
	}
	sel, err := kits.NewSelector(reject)
	if err != nil {
		return nil, kitRequestError(err)
	}
	if xerr := opts.check(); xerr != nil {
		return nil, xerr
	}
	return &kitRequest{refs: norm, reject: sel.Rejected(), opts: opts.clone()}, nil
}

// kitRequestError converts an error of a check of package kits to an
// *Error with CodeInvalid. The message of a *kits.Error has no argument
// value.
func kitRequestError(err error) *Error {
	var ke *kits.Error
	if errors.As(err, &ke) {
		return &Error{Code: CodeInvalid, Message: cleanText(ke.Message, maxErrText), Reason: ke.Reason}
	}
	return &Error{Code: CodeInvalid, Message: cleanText(err.Error(), maxErrText), Reason: ReasonKitInvalid}
}

// refRefs returns the references of refs.
func refRefs(refs []kits.RefArgs) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.Ref)
	}
	return out
}

// checkOrgKitRefs checks kit references against kits_allowed of the
// organisation policy. hint replaces orgHint when it is not empty.
func checkOrgKitRefs(oc *orgpolicy.Constraints, refs []string, hint string) *Error {
	if oc == nil {
		return nil
	}
	if oc.FailClosed() {
		return errOrgInvalid(oc)
	}
	for _, r := range refs {
		if oc.KitAllowed(r) || kits.IsAgentRef(r) && !oc.NoKits {
			// An agent base is a template of the user or of Sandpit, and
			// no user can give its reference.
			continue
		}
		if oc.NoKits {
			return errOrgLocked(hint, "the organisation policy does not allow kits")
		}
		return errOrgLocked(hint, "the organisation policy does not allow the kit %s", cleanText(r, 512))
	}
	return nil
}

// checkOrgKitTypes checks the selected capability types against
// denied_kit_capabilities of the organisation policy.
func checkOrgKitTypes(oc *orgpolicy.Constraints, types map[string]bool, hint string) *Error {
	if oc == nil {
		return nil
	}
	if oc.FailClosed() {
		return errOrgInvalid(oc)
	}
	for _, t := range slices.Sorted(maps.Keys(types)) {
		if oc.KitCapabilityAllowed(t) {
			continue
		}
		h := hint
		if h == "" {
			h = "Turn the capability off (sandpit create --reject-capability " + kits.ShortType(t) + "), or ask your administrator. Run: sandpit policy org show"
		}
		return errOrgLocked(h, "the organisation policy does not allow the kit capability %s", kits.ShortType(t))
	}
	return nil
}

// composed is the result of composeKits.
type composed struct {
	comp *kits.Composition
	plan *kits.Plan
	// asked tells that the user answered a kit approval.
	asked bool
	// base is the template of the agent under mixin kits, or nil. Its lease
	// is at its end.
	base *kitBase
	// tpl is the composed image in the template store, and release ends
	// its lease.
	tpl     *templates.Template
	release func()
}

// composeKits pulls the kits of kr that the kit store does not have, or
// each kit when refresh is true, composes them, checks the organisation
// policy and the grant, and records the composed image. The caller holds
// the operation lock of e. A forced remove of e stops the work. With
// approved not nil, a surface that approved covers needs no new approval:
// a recreate passes the surface of the old kit state.
func (m *manager) composeKits(ctx context.Context, e *entry, kr *kitRequest, refresh bool, approved *spec.Surface, progress func(string)) (*composed, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	sb, _ := m.snapshot(e)
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return nil, newError(CodeUnavailable, "", "the kits of sandbox %s were not composed: %v", sb.Name, errPullRemoved)
	}
	defer done()
	stopped := func(err error) error {
		if errors.Is(context.Cause(cctx), errPullRemoved) {
			return newError(CodeUnavailable, "", "the kits of sandbox %s were not composed: %v", sb.Name, errPullRemoved)
		}
		return err
	}
	if err := m.pullKits(cctx, kr.refs, refresh, progress); err != nil {
		return nil, stopped(err)
	}
	src := m.tpl.KitSource(templates.KitSourceOptions{})
	defer src.Close()
	rec := &recordingSource{src: src, got: map[string]*kits.Stored{}}
	// The kit.env expansion needs facts of the workload kit before the
	// composition. A kit that cannot load gives its error in Compose.
	wl, _ := kits.PeekWorkload(cctx, kr.refs, rec)
	refs, from := kr.refs, kits.Source(rec)
	base, err := m.kitBaseOf(cctx, e, kr, rec, progress)
	if err != nil {
		return nil, stopped(err)
	}
	if base != nil {
		defer base.Release()
		st, err := base.stored(sb.Agent, kr.base.def)
		if err != nil {
			return nil, kitRequestError(err)
		}
		refs, from = withAgentBase(refs, rec, sb.Agent, st)
	}
	compose := func(ctx context.Context, reject []string) (*kits.Composition, error) {
		sel, err := kits.NewSelector(reject)
		if err != nil {
			return nil, err
		}
		m.backendKitClaims(ctx, sb, sel)
		withheld := m.kitHostClaims(ctx, sb, kr.opts, sel)
		env := kitComposeEnv(sb, sel, wl)
		if base != nil {
			env["HOME"] = agentHome
		}
		c, err := kits.Compose(ctx, refs, kits.ComposeOptions{Source: from, Selector: sel, VerifyLayers: true, Env: env})
		return c, kitHostError(err, withheld)
	}
	progress("composing the kits")
	c, err := compose(cctx, kr.reject)
	if err != nil {
		return nil, stopped(kitError(err, CodeUnavailable, firstMissing(kr.refs, rec)))
	}
	oc := m.orgConstraints()
	var units []string
	for _, u := range c.Kits {
		units = append(units, u.Reference)
	}
	if xerr := checkOrgKitRefs(oc, units, ""); xerr != nil {
		return nil, xerr
	}
	if xerr := checkOrgKitTypes(oc, selectedTypes(c), ""); xerr != nil {
		return nil, xerr
	}
	published := rec.published()
	var appr *kitApproval
	if approved != nil && len(spec.DiffWidenings(*approved, c.Surface)) == 0 {
		// The surface of the sandbox covers the new surface: no new
		// approval.
		plan, err := kits.NewPlan(kits.PlanInput{Composition: c, Grant: approved, Published: published})
		if err != nil {
			return nil, grantKitError(err)
		}
		appr = &kitApproval{Composition: c, Plan: plan}
	} else {
		recompose := func(ctx context.Context, reject []string) (*kits.Composition, error) {
			return compose(ctx, append(slices.Clone(kr.reject), reject...))
		}
		if appr, err = m.approveKitsWith(cctx, sb.Name, c, published, recompose); err != nil {
			return nil, stopped(err)
		}
		c = appr.Composition
		if xerr := checkOrgKitTypes(oc, selectedTypes(c), ""); xerr != nil {
			return nil, xerr
		}
	}
	digests := make([]string, 0, len(c.Lock.Kits))
	for _, k := range c.Lock.Kits {
		if !kits.IsAgentRef(k.Reference) {
			digests = append(digests, k.Digest)
		}
	}
	progress("making the image of the kits")
	t, err := m.tpl.CommitAssembled(cctx, templates.AssembledOptions{
		Image: c.Image, Tag: c.Tag(), Kits: digests, Artefacts: m.pullOptions(ctx, e),
	}, progress)
	if err != nil {
		return nil, stopped(newError(CodeInternal, "Run: sandpit doctor", "cannot make the image of the kits of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText)))
	}
	t, release, err := m.tpl.Acquire(ctx, t.Digest)
	if err != nil {
		return nil, newError(CodeConflict, "Try again.", "the image of the kits of sandbox %s was removed while the sandbox was being made", sb.Name)
	}
	return &composed{comp: c, plan: appr.Plan, asked: appr.Asked, base: base, tpl: t, release: release}, nil
}

// composedRef returns the template reference of the composed image of cp.
func composedRef(cp *composed) string {
	if ref, err := templates.ComposedRef(cp.comp.Tag()); err == nil {
		return ref
	}
	return cp.tpl.Ref
}

// createKits is the kit step of a create, after the composition: it
// translates the composition, gives the plan to the handlers
// (kitHandler.Prepare) and keeps the kit state. sb is a copy of the new
// sandbox. The caller holds the operation lock of e, and removes the
// sandbox when createKits fails.
func (m *manager) createKits(ctx context.Context, e *entry, sb *Sandbox, kr *kitRequest, cp *composed) error {
	tr, err := kitTranslation(cp.comp, sb, nil)
	if err != nil {
		return err
	}
	st, err := cp.comp.State()
	if err != nil {
		return grantKitError(err)
	}
	st.SandboxID = sb.ID
	opts := KitOptions{}
	if o := kr.opts.clone(); o != nil {
		opts = *o
	}
	// From here on, the rollback of the create calls kitHandler.Removed.
	m.mu.Lock()
	e.kit = st
	m.mu.Unlock()
	kc := &kitCreate{m: m, e: e, sb: sb, comp: cp.comp, plan: cp.plan, tr: tr, opts: opts}
	kc.baseDocker = onAgentBase(cp.comp) && m.baseDocker()
	if err := prepareKitHandlers(ctx, kc, nil); err != nil {
		return err
	}
	if err := m.setKitState(e, st, kr.opts, kr.baseSummary(cp)); err != nil {
		return err
	}
	m.warnRetained(e, st)
	m.log.Info("sandbox kits composed", "sandbox", sb.Name, "kits", len(kits.UserRefs(st.Refs)), "contributions", len(st.Kits), "asked", cp.asked)
	return nil
}

// sameRefArgs tells if two lists of normalised references have the same
// references and arguments in the same order.
func sameRefArgs(a, b []kits.RefArgs) bool {
	return slices.EqualFunc(a, b, func(x, y kits.RefArgs) bool {
		return x.Ref == y.Ref && maps.Equal(x.Args, y.Args)
	})
}

// checkReuseKits checks a create request with kits against the sandbox
// that it finds. The kits and their arguments are fixed at create. Types
// to turn off and kit options that the request gives must also be the
// same. The caller holds m.mu.
func checkReuseKits(e *entry, kr *kitRequest, req CreateRequest) *Error {
	if kr == nil {
		return nil
	}
	name := e.sb.Name
	hint := "The kits are fixed at create. Make the sandbox again with other kits (sandpit recreate " + name + " --kit REF), or give another name."
	if e.sb.Kit == nil || e.kit == nil || !sameRefArgs(kits.UserRefs(e.kit.Refs), kr.refs) {
		return newError(CodeConflict, hint, "sandbox %s exists with other kits", name)
	}
	if len(req.RejectCapabilities) > 0 && !slices.Equal(kr.reject, e.kit.Rejected) {
		return newError(CodeConflict, hint, "sandbox %s exists with other capabilities turned off", name)
	}
	if req.KitOptions != nil {
		have := KitOptions{}
		if o := e.sb.Kit.Options.clone(); o != nil {
			have = *o
		}
		if !reflect.DeepEqual(have, *kr.opts) {
			return newError(CodeConflict, hint, "sandbox %s exists with other kit options", name)
		}
	}
	return nil
}

// pullKits pulls each kit of refs that the kit store does not have. With
// refresh, it pulls each kit again, so that a tag that moved gives the new
// kit; a kit that the store has stays in use when the pull fails.
func (m *manager) pullKits(ctx context.Context, refs []kits.RefArgs, refresh bool, progress func(string)) error {
	pctx, cancel := context.WithTimeout(ctx, m.pullTimeout)
	defer cancel()
	for _, r := range refs {
		have, findErr := m.tpl.FindKit(r.Ref)
		if findErr == nil && !refresh {
			if xerr := m.checkSigned(r.Ref, have, "sandpit kit pull"); xerr != nil {
				return xerr
			}
			continue
		}
		progress("pulling the kit " + r.Ref)
		if _, err := m.tpl.PullKit(pctx, r.Ref, progress); err != nil {
			var xerr *Error
			if errors.As(err, &xerr) && xerr.Code == CodeForbidden {
				return xerr // The signature rules.
			}
			if findErr == nil && ctx.Err() == nil {
				if xerr := m.checkSigned(r.Ref, have, "sandpit kit pull"); xerr != nil {
					return xerr
				}
				m.log.Info("the kit pull failed; the sandbox uses the kit in the store", "kit", r.Ref, "err", cleanText(err.Error(), maxErrText))
				continue
			}
			if errors.Is(pctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				return newError(CodeUnavailable, "Check the network and the registry, then try again: sandpit kit pull "+r.Ref,
					"the pull of the kit %s did not finish in %s", r.Ref, m.pullTimeout)
			}
			return kitError(err, CodeUnavailable, r.Ref)
		}
	}
	return nil
}

// kitComposeEnv returns the runtime overrides of the kit.env expansion of
// the kits of sb (Kit Specification, SPEC-v3 §6.1). wl holds the facts of
// the workload kit. The layers are, in order:
//
//   - HOME, when the agent user runs the workload (no sbx@1): the guest
//     sets HOME to the home of that user.
//   - The environment of the sandbox.
//   - With sbx@1, when the host gives it and the user did not turn it off,
//     the sandbox variables: IS_SANDBOX, SANDBOX_NAME, SANDBOX_ID and
//     WORKSPACE_DIR. The workspace is the workdir of the sandbox: the
//     guest path of the host workspace, or for a mountless sandbox the
//     WORKDIR of the workload kit (or /home/agent/workspace).
//
// With sbx@1, the image user runs the workload. The daemon does not know
// the home of that user before the guest starts, so HOME then comes only
// from the image config or the environment of the sandbox.
func kitComposeEnv(sb *Sandbox, sel *kits.Selector, wl kits.Workload) map[string]string {
	sbx := wl.Sbx && sel != nil && sel.Claimed[spec.CapabilitySbx] && !sel.Reject[spec.CapabilitySbx]
	env := map[string]string{}
	if !sbx {
		env["HOME"] = agentHome
	}
	maps.Copy(env, sb.Env)
	if !sbx {
		return env
	}
	env["IS_SANDBOX"] = "1"
	env["SANDBOX_NAME"] = sb.Name
	delete(env, "SANDBOX_ID")
	if sb.ID != "" {
		env["SANDBOX_ID"] = sb.ID
	}
	delete(env, "WORKSPACE_DIR")
	switch {
	case sb.Mode != ModeMountless:
		if sb.Workdir != "" {
			env["WORKSPACE_DIR"] = sb.Workdir
		}
	case isAbsClean(wl.WorkingDir) && wl.WorkingDir != "/":
		env["WORKSPACE_DIR"] = wl.WorkingDir
	default:
		env["WORKSPACE_DIR"] = defaultAgentWorkdir
	}
	return env
}

// kitPlanEnv is the environment of a composition that has no sandbox yet:
// a kit grant, an inspection or the plan of an import. It is the
// environment of kitComposeEnv for a mountless sandbox with no name, no ID
// and no variables, so each kit.env reference of a runtime variable
// expands. With sbx@1, SANDBOX_NAME and SANDBOX_ID are empty.
func kitPlanEnv(sel *kits.Selector, wl kits.Workload) map[string]string {
	env := kitComposeEnv(&Sandbox{Mode: ModeMountless}, sel, wl)
	if _, sbx := env["IS_SANDBOX"]; sbx {
		if _, ok := env["SANDBOX_ID"]; !ok {
			env["SANDBOX_ID"] = ""
		}
	}
	return env
}

// kitTranslation translates a composition for the sandbox sb. env is the
// environment of the container, or nil for the environment of the
// composition. The workspace of sbx@1 (WORKSPACE_DIR) is the workdir of
// the sandbox: the guest path of the host workspace, or the WORKDIR of the
// image for a mountless sandbox.
func kitTranslation(c *kits.Composition, sb *Sandbox, env map[string]string) (*kits.Translation, error) {
	o := kits.TranslateOptions{Sandbox: sb.Name, SandboxID: sb.ID, Env: env, WorkspaceDir: sb.Workdir}
	tr, err := kits.Translate(c, o)
	if err != nil {
		return nil, grantKitError(err)
	}
	if onAgentBase(c) {
		applyKitBase(&tr.Config)
	}
	return tr, nil
}

// prepareKitHandlers gives the plan to the handler of each selected type:
// Prepare for a create, or Recreate with the old kit state old.
func prepareKitHandlers(ctx context.Context, kc *kitCreate, old *kits.KitState) error {
	types := selectedTypes(kc.comp)
	if old != nil {
		maps.Copy(types, stateTypes(old))
	}
	for _, h := range kitHandlersFor(types) {
		var err error
		if old != nil {
			err = h.Recreate(ctx, kc, old)
		} else {
			err = h.Prepare(ctx, kc)
		}
		if err != nil {
			return asError(err, CodeInternal)
		}
	}
	return nil
}

// kitEntryHandlers returns the handlers of the kit state of e.
func (m *manager) kitEntryHandlers(e *entry) []kitHandler {
	m.mu.Lock()
	st := e.kit
	m.mu.Unlock()
	if st == nil {
		return nil
	}
	return kitHandlersFor(stateTypes(st))
}

// kitStopped tells the handlers of e that the sandbox stopped.
func (m *manager) kitStopped(e *entry) {
	for _, h := range m.kitEntryHandlers(e) {
		h.Stopped(e)
	}
	m.mu.Lock()
	e.kitRun = nil
	m.mu.Unlock()
}

// kitRemoved tells the handlers of e that the sandbox goes.
func (m *manager) kitRemoved(e *entry) {
	for _, h := range m.kitEntryHandlers(e) {
		h.Removed(e)
	}
	m.mu.Lock()
	e.kitRun = nil
	m.mu.Unlock()
}

// setKitState sets the kit state of e and its summary, and writes
// kit.json. base is the template of the agent under mixin kits, or nil. The caller holds the operation lock of e. The state file of
// the sandbox is written by the caller.
func (m *manager) setKitState(e *entry, st *kits.KitState, opts *KitOptions, base *KitBase) error {
	data, err := st.Marshal()
	if err != nil {
		return grantKitError(err)
	}
	m.mu.Lock()
	id := e.sb.ID
	gone := e.gone
	m.mu.Unlock()
	if gone {
		return newError(CodeNotFound, "", "the sandbox was removed")
	}
	dir := m.paths.SandboxDataDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return newError(CodeInternal, "", "cannot write the kit state: %s", cleanText(err.Error(), maxErrText))
	}
	if err := m.writeState(filepath.Join(dir, kitStateFile), data); err != nil {
		return newError(CodeInternal, "", "cannot write the kit state: %s", cleanText(err.Error(), maxErrText))
	}
	m.mu.Lock()
	e.kit = st
	e.sb.Kit = &KitSummary{Refs: refRefs(kits.UserRefs(st.Refs)), Base: base.clone(), Phase: st.Phase, Options: opts.clone()}
	m.mu.Unlock()
	return nil
}

// setKitPhase records the kit phase of e in its kit state and in its
// summary, and writes both state files.
func (m *manager) setKitPhase(e *entry, phase string) error {
	m.mu.Lock()
	if e.kit == nil || e.sb.Kit == nil {
		m.mu.Unlock()
		return nil
	}
	st := *e.kit
	st.Phase = phase
	opts, base := e.sb.Kit.Options, e.sb.Kit.Base
	m.mu.Unlock()
	if err := m.setKitState(e, &st, opts, base); err != nil {
		return err
	}
	return m.save(e)
}

// readKitState reads kit.json of the sandbox sb. A file that is missing or
// not valid gives an error; the sandbox then cannot start until a
// recreate.
func readKitState(dir string, sb *Sandbox) (*kits.KitState, error) {
	f, err := os.Open(filepath.Join(dir, kitStateFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, kits.MaxStateBytes+1))
	if err != nil {
		return nil, err
	}
	st, err := kits.ParseState(data)
	if err != nil {
		return nil, err
	}
	if st.SandboxID != sb.ID {
		return nil, errors.New("the kit state is for another sandbox")
	}
	// A recreate with other kits writes the kit state before the state file
	// of the sandbox. When it did not end, the kit state counts.
	if sb.Repair != RepairRecreate && (!slices.Equal(refRefs(kits.UserRefs(st.Refs)), sb.Kit.Refs) || onAgent(st) != sb.Kit.OnAgent()) {
		return nil, errors.New("the kit state does not have the kits of the sandbox")
	}
	return st, nil
}

// KitState returns the kit state of a sandbox (an ID or a name): the
// references, the lock, the selection records, the surface and the phase.
// Each argument value is RedactedValue, and the copy has no descriptors,
// so that it can go to the API. The surface stays as it is. A sandbox
// with no kits gives CodeNotFound.
func (m *Manager) KitState(key string) (*kits.KitState, error) { return m.impl.kitState(key) }

func (m *manager) kitState(key string) (*kits.KitState, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	m.mu.Lock()
	st, sum, name := e.kit, e.sb.Kit, e.sb.Name
	m.mu.Unlock()
	switch {
	case st != nil:
		return redactKitState(st), nil
	case sum != nil:
		return nil, newError(CodeConflict, "Make the sandbox again from its kits: sandpit recreate "+name+" --kit REF",
			"the kit state of sandbox %s is missing or not valid", name)
	}
	return nil, newError(CodeNotFound, "", "sandbox %s has no kits", name)
}

// minRedact is the shortest private value that redactText replaces in a
// text, as in package kits. A shorter value would replace parts of many
// other texts.
const minRedact = 4

// redactKitState returns a copy of st with each argument value and each
// argument export replaced by RedactedValue, and with no descriptors. The
// selection records can repeat a value in a longer text: redactText
// replaces it there too. The surface stays as it is: it is the grant that
// the user approves, with the host paths and the host ports that the kits
// get. The approval (kits.Plan) and the stored grant show the same
// entries.
func redactKitState(st *kits.KitState) *kits.KitState {
	c := *st
	private := kitPrivateValues(st)
	c.Refs = redactRefArgs(kits.UserRefs(st.Refs))
	c.LockJSON = redactLock(st.LockJSON, private)
	c.Descriptor = nil
	c.WorkingDir = redactText(st.WorkingDir, private)
	c.Kits = make([]kits.StateKit, 0, len(st.Kits))
	for _, k := range st.Kits {
		if kits.IsAgentRef(k.Reference) {
			// The template of the agent is in KitSummary.Base.
			continue
		}
		c.Kits = append(c.Kits, kits.StateKit{
			Reference: k.Reference, Digest: k.Digest, Image: k.Image,
			Args: redactValues(k.Args), Env: redactValues(k.Env),
		})
	}
	c.Selections = redactJSON(st.Selections, private)
	c.Surface = redactJSON(st.Surface, nil) // a copy
	c.Rejected = slices.Clone(st.Rejected)
	return &c
}

// kitPrivateValues returns the argument values and the argument exports
// of st.
func kitPrivateValues(st *kits.KitState) []string {
	var out []string
	for _, r := range st.Refs {
		for _, v := range r.Args {
			out = append(out, v)
		}
	}
	for _, k := range st.Kits {
		for _, v := range k.Args {
			out = append(out, v)
		}
		for _, v := range k.Env {
			out = append(out, v)
		}
	}
	return out
}

// redactJSON returns a copy of v with each private value replaced by
// RedactedValue in each text and each key of its JSON form. A value that
// does not give JSON again gives the zero value of its type.
func redactJSON[T any](v T, private []string) T {
	var zero T
	data, err := json.Marshal(v)
	if err != nil {
		return zero
	}
	var tree any
	if err := json.Unmarshal(data, &tree); err != nil {
		return zero
	}
	data, err = json.Marshal(redactTree(tree, private))
	if err != nil {
		return zero
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		return zero
	}
	return out
}

// redactTree replaces the private values in each text and each key of a
// decoded JSON value.
func redactTree(v any, private []string) any {
	switch t := v.(type) {
	case string:
		return redactText(t, private)
	case []any:
		for i := range t {
			t[i] = redactTree(t[i], private)
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[redactText(k, private)] = redactTree(x, private)
		}
		return out
	}
	return v
}

// redactText replaces each private value of at least minRedact bytes in s
// by RedactedValue.
func redactText(s string, private []string) string {
	for _, p := range private {
		if len(p) >= minRedact {
			s = strings.ReplaceAll(s, p, RedactedValue)
		}
	}
	return s
}

// redactRefArgs returns a copy of refs with each argument value replaced.
func redactRefArgs(refs []kits.RefArgs) []kits.RefArgs {
	out := make([]kits.RefArgs, 0, len(refs))
	for _, r := range refs {
		out = append(out, kits.RefArgs{Ref: r.Ref, Args: redactValues(r.Args)})
	}
	return out
}

// redactValues returns a copy of m with each value replaced, or nil.
func redactValues(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k := range m {
		out[k] = RedactedValue
	}
	return out
}

// redactLock returns the lock raw with each argument value replaced. The
// permissions of each kit in the lock can repeat a value in a longer text:
// redactText replaces it there, as in the surface of the kit state. A lock
// that is not valid gives nil.
func redactLock(raw []byte, private []string) json.RawMessage {
	l, err := resolve.ParseLock(raw)
	if err != nil {
		return nil
	}
	for i := range l.Kits {
		l.Kits[i].Args = redactValues(l.Kits[i].Args)
		l.Kits[i].Permissions = redactJSON(l.Kits[i].Permissions, private)
	}
	out, err := l.Marshal()
	if err != nil {
		return nil
	}
	return out
}

// Recreate makes the root disk of a kit sandbox (an ID or a name) again.
// It resolves the kits of the sandbox again, or the kits of req, asks for
// the permissions that the sandbox did not have (a kit approval, or the
// error ReasonKitApprovalRequired), records the new composed image, and
// replaces the root disk. The sandbox keeps its ID, its name, its
// workspace, its volumes and its Docker data. A running sandbox stops, and
// starts again after the recreate. The kits then run their install phase
// again. The operation has the kind OpRecreate and cannot be cancelled.
func (m *Manager) Recreate(ctx context.Context, key string, req RecreateRequest) (*Operation, error) {
	return m.impl.recreate(ctx, key, req)
}

func (m *manager) recreate(ctx context.Context, key string, req RecreateRequest) (*Operation, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	m.mu.Lock()
	sb := cloneSandbox(e.sb)
	st := e.kit
	m.mu.Unlock()
	if xerr := checkRepair(sb); xerr != nil && sb.Repair != RepairRecreate {
		return nil, xerr
	}
	if sb.Kit == nil {
		return nil, newError(CodeConflict, "Only a sandbox with kits can be made again.", "sandbox %s has no kits", sb.Name)
	}
	if sb.Helper != nil {
		return nil, newError(CodeConflict, "", "sandbox %s is an MCP helper sandbox", sb.Name)
	}
	refs := req.Kits
	reject := req.RejectCapabilities
	if refs == nil {
		if st == nil {
			return nil, newError(CodeConflict, "Give the kits with their arguments again: sandpit recreate "+sb.Name+" --kit REF",
				"the kit state of sandbox %s is missing or not valid", sb.Name)
		}
		refs = kits.UserRefs(st.Refs)
	}
	if reject == nil && st != nil {
		reject = st.Rejected
	}
	opts := req.KitOptions
	if opts == nil {
		opts = sb.Kit.Options
	}
	oc := m.orgConstraints()
	kr, xerr := checkKitRequest(oc, refs, reject, opts)
	if xerr != nil {
		return nil, xerr
	}
	kr.base = m.recreateBase(sb)
	m.noteTerminal(ctx, e)
	return m.runOp(OpRecreate, sb.ID, sb.Name, m.withGuestReady(e, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		// The old composed image, or the new one of a recreate that
		// failed, can lose its last sandbox. The prune starts after
		// runRecreate released its lease on the new image.
		defer m.goBackground(func() { m.pruneTemplatesAfter(opID) })
		return m.runRecreate(ctx, e, kr, req.Kits != nil, opID)
	}))
}

// runRecreate is the recreate operation. The new composition, the approval
// and the image come first, while the sandbox can still run: an error
// there changes nothing. newKits tells that the request gave the kits.
func (m *manager) runRecreate(ctx context.Context, e *entry, kr *kitRequest, newKits bool, opID string) (*Sandbox, *templates.Template, error) {
	if err := lockEntry(ctx, e); err != nil {
		return nil, nil, err
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return nil, nil, xerr
	}
	sb, _ := m.snapshot(e)
	switch sb.State {
	case StateCreating, StateRemoving:
		return nil, nil, newError(CodeConflict, "", "sandbox %s is %s", sb.Name, sb.State)
	}
	if xerr := checkRepair(sb); xerr != nil && sb.Repair != RepairRecreate {
		return nil, nil, xerr
	}
	drv := m.drivers[sb.Backend]
	if drv == nil {
		return nil, nil, newError(CodeUnavailable, "Run: sandpit doctor", "the backend %s of sandbox %s is not available", sb.Backend, sb.Name)
	}
	if xerr := checkRecreateData(sb, drv); xerr != nil {
		return nil, nil, xerr
	}
	if xerr := m.checkRestoring(sb); xerr != nil {
		return nil, nil, xerr
	}
	if xerr := recreateHistoryError(sb, m.historyGap(sb)); xerr != nil {
		return nil, nil, xerr
	}
	m.mu.Lock()
	old := e.kit
	m.mu.Unlock()
	progress := m.progress(opID, sb.Name)
	var approved *spec.Surface
	if old != nil {
		s := old.Surface
		approved = &s
	}
	cp, err := m.composeKits(ctx, e, kr, true, approved, progress)
	if err != nil {
		return nil, nil, err
	}
	defer cp.release()
	if old != nil && string(old.LockJSON) == string(cp.comp.LockJSON) {
		m.log.Info("the kits of the sandbox did not change; the recreate keeps the lock", "sandbox", sb.Name)
	}
	tr, err := kitTranslation(cp.comp, sb, nil)
	if err != nil {
		return nil, nil, err
	}
	st, err := cp.comp.State()
	if err != nil {
		return nil, nil, grantKitError(err)
	}
	st.SandboxID = sb.ID
	opts := KitOptions{}
	if kr.opts != nil {
		opts = *kr.opts.clone()
	}
	kc := &kitCreate{m: m, e: e, sb: sb, comp: cp.comp, plan: cp.plan, tr: tr, opts: opts, recreate: true}
	kc.baseDocker = cp.base != nil && m.baseDocker()
	oldForHandlers := old
	if oldForHandlers == nil {
		oldForHandlers = &kits.KitState{}
	}
	if err := prepareKitHandlers(ctx, kc, oldForHandlers); err != nil {
		return nil, nil, err
	}

	running := sb.State == StateRunning || sb.State == StateStarting
	// The sandbox of a recreate that did not end starts again too.
	startAgain := running || sb.StartAgain
	if running {
		progress("stopping the sandbox")
		if m.hasHistory(sb) {
			if xerr := recreateHistoryError(sb, m.saveHistory(ctx, e).gap()); xerr != nil {
				return nil, nil, xerr
			}
		}
		// Also when the daemon stops before the recreate ends.
		m.update(e, func(s *Sandbox) { s.StartAgain = true })
		if err := m.doStop(ctx, e, defaultStopTimeout); err != nil {
			m.dropStartAgain(e)
			return nil, nil, err
		}
	}
	progress("making the root disk again")
	// The marker goes to the disk before the root disk changes: after a
	// stop of the daemon, a start must not use a root disk with the parts
	// of two kits, or the phase of the old kits with an empty disk.
	if err := m.markRecreate(e); err != nil {
		if startAgain {
			serr := m.doStart(ctx, e, opID)
			if serr != nil {
				m.log.Warn("the sandbox did not start again", "sandbox", sb.Name, "err", asError(serr, CodeInternal).Message)
			}
			m.endStartAgain(e, serr)
		}
		return nil, nil, newError(CodeInternal, "Free some disk space, then try again.",
			"cannot write the state of sandbox %s, so its root disk did not change: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	if err := m.resetRootDisk(ctx, drv, sb.ID); err != nil {
		xerr := newError(CodeInternal, "Run: sandpit doctor", "cannot remove the root disk of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		m.setState(e, StateError, xerr.Message)
		return nil, nil, xerr
	}
	// From here on, the old root disk is gone: an error leaves the
	// sandbox in the error state with the marker, and a new recreate
	// repairs it.
	if err := m.setKitState(e, st, kr.opts, kr.baseSummary(cp)); err != nil {
		xerr := asError(err, CodeInternal)
		m.setState(e, StateError, xerr.Message)
		return nil, nil, xerr
	}
	// The resources of the new kits apply with the new kit state.
	kc.commitKitResources()
	m.mu.Lock()
	e.sb.Template = TemplateRef{Ref: composedRef(cp), Digest: cp.tpl.Digest}
	e.sb.History = &HistoryState{Complete: true} // a new disk
	if newKits {
		// The arguments of the environment file do not apply now.
		e.sb.Labels = maps.Clone(e.sb.Labels)
		delete(e.sb.Labels, envKitArgsLabel)
	}
	if cp.base != nil {
		e.sb.Template.Base = baseOf(cp.base.Template)
	}
	if e.sb.Clone != nil {
		// The clone was on the old root disk: the next start makes it
		// again.
		c := *e.sb.Clone
		c.Ready = false
		e.sb.Clone = &c
	}
	if e.sb.Mode == ModeMountless {
		e.sb.Workdir = templateWorkdir(cp.tpl)
	}
	m.mu.Unlock()
	if err := m.save(e); err != nil {
		xerr := newError(CodeInternal, "", "cannot write the state of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		m.setState(e, StateError, xerr.Message)
		return nil, nil, xerr
	}
	nsb, ags := m.snapshot(e)
	if err := drv.Prepare(ctx, m.buildSpec(ctx, nsb, ags, cp.tpl)); err != nil {
		xerr := newError(CodeInternal, "", "cannot prepare the disk of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		m.setState(e, StateError, xerr.Message)
		return nil, nil, xerr
	}
	if err := m.dropMarker(e); err != nil {
		m.setState(e, StateError, asError(err, CodeInternal).Message)
		return nil, nil, err
	}
	m.log.Info("sandbox recreated from its kits", "sandbox", sb.Name, "kits", len(kits.UserRefs(st.Refs)), "asked", cp.asked)
	if startAgain {
		err := m.doStart(ctx, e, opID)
		m.endStartAgain(e, err)
		if err != nil {
			return m.answer(e), nil, err
		}
	}
	return m.answer(e), nil, nil
}

// checkRecreateData refuses a recreate that would remove work that is
// only on the root disk: the clone of a sandbox in clone mode, and the
// changes of a sandbox in review mode on a backend that keeps them in
// its disk image.
func checkRecreateData(sb *Sandbox, drv backend.Driver) *Error {
	hint := "Save the work first, then remove the sandbox (sandpit rm " + sb.Name + ") and make it again with the kits."
	if sb.Clone != nil && sb.Clone.Ready {
		return newError(CodeConflict, "Fetch the commits of the clone: "+gitCommand(sb.Clone.Source, "fetch", sb.Clone.Remote)+". "+hint,
			"sandbox %s keeps its clone on its root disk, and a recreate removes the root disk", sb.Name)
	}
	if _, ok := drv.(backend.DiskMover); ok && sb.Mode == ModeReview {
		return newError(CodeConflict, "Apply or discard the changes (sandpit diff "+sb.Name+"). "+hint,
			"sandbox %s keeps its review changes on its root disk, and a recreate removes the root disk", sb.Name)
	}
	return nil
}

// recreateHistoryError refuses a recreate that would remove conversations
// of the agent that are only on the root disk. gap tells why the history
// does not have them, or it is empty.
func recreateHistoryError(sb *Sandbox, gap string) *Error {
	if gap == "" {
		return nil
	}
	return newError(CodeConflict, "To copy them, start the sandbox and stop it again. When you do not need them, remove the sandbox (sandpit rm "+sb.Name+") and make it again with the kits.",
		"a recreate removes the root disk of sandbox %s with its conversations. %s", sb.Name, strings.TrimSuffix(gap, "."))
}

// rootResetter is an optional interface of a backend driver. ResetRoot
// removes the changes of the stopped sandbox id to its root file system,
// and keeps its other data.
type rootResetter interface {
	ResetRoot(ctx context.Context, id string) error
}

// treeRemover is an optional interface of a backend driver: it removes a
// folder that can hold files of subordinate IDs.
type treeRemover interface {
	RemoveTree(ctx context.Context, dir string) error
}

// resetRootDisk removes the changes of the stopped sandbox id to its root
// file system. A driver that implements rootResetter does the work. A
// driver with a disk image file (backend.DiskMover) loses that file; the
// next Prepare makes an empty one. Otherwise the upper layer and the work
// folder of the overlay go. The paths are fixed names in the data folder
// of the sandbox, never names from the guest. Drv.Prepare makes the
// folders again.
func (m *manager) resetRootDisk(ctx context.Context, drv backend.Driver, id string) error {
	if r, ok := drv.(rootResetter); ok {
		return r.ResetRoot(ctx, id)
	}
	if dm, ok := drv.(backend.DiskMover); ok {
		p, err := dm.DiskFile(id)
		if err != nil {
			return err
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data := m.paths.SandboxDataDir(id)
	for _, name := range []string{vmmconf.UpperDir, vmmconf.WorkDir} {
		dir := filepath.Join(data, name)
		if tr, ok := drv.(treeRemover); ok {
			if err := tr.RemoveTree(ctx, dir); err != nil {
				return err
			}
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}
