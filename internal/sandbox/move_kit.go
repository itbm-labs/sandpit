package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/resolve"
	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// Moving kit sandboxes.
//
// The manifest of a kit sandbox has the kit extension
// (move.KitExtension): the kit references with their arguments, the lock,
// the SHA-256 of the permission surface, the capability types that the
// user turned off, and the kit phase. The extension holds argument
// values. No log, event or error holds it, and a message gives a path of
// the kits only with the argument values replaced.
//
// The export (kitExtension) reads the kit state of the sandbox. The
// template of the sandbox is the composed image of its kits, so the
// bundle carries it as any other template.
//
// The plan of the target (planKits):
//
//   - checks the references, the arguments and kits_allowed of the
//     organisation policy, and the lock against the references;
//   - finds each kit in the kit store of the target by the digest of the
//     lock. The import pulls a registry kit that the store does not have
//     by that digest. Then the kit state names the kit with the digest,
//     not with the tag of the source. A kit from an OCI layout or from a
//     local build must be in the store: the target never reads a host
//     path that a bundle names. Else the plan has the problem
//     ProblemKitMissing;
//   - when the store has all kits, composes them as the import does, and
//     compares the surface with the grant of the target. When no grant
//     covers it and nobody can approve it, the plan has the problem
//     ProblemKitApprovalRequired;
//   - warns that kit volumes, host-mount folders and kit options do not
//     move, and names the kept volumes of the new name on the target,
//     which the sandbox gets again with their data.
//
// The import (composeMovedKits, then createMovedKits) pulls the kits,
// composes them with the types that the source turned off, checks that
// each kit has the digest of the lock, and asks the target to approve the
// permissions that its grant does not cover (approveKitsWith). Then the
// handlers get the plan, and the sandbox gets its kit state. The template
// of the new sandbox is the composed image of the source with the
// changes of the sandbox: the import does not make the composed image
// again. The sandbox keeps the kit phase of the source when the kits have
// the same permissions on the target. Else the install phase runs again
// at the first start.

// The problems of the import of a kit sandbox (ImportProblem.Code).
const (
	// ProblemKitMissing: a kit of the sandbox is not in the kit store of
	// the target, and the target cannot pull it: a kit from an OCI layout
	// or from a local build.
	ProblemKitMissing = "kit_missing"
	// ProblemKitApprovalRequired: the kits ask for permissions that no
	// grant of the target covers, and nobody can approve them there.
	ProblemKitApprovalRequired = "kit_approval_required"
)

// maxKitDigest is the longest kit digest: "sha512:" and 128 hex digits.
const maxKitDigest = 7 + 128

// moveKitSpec is the checked kit extension of a manifest.
type moveKitSpec struct {
	// refs are the kits to compose with their arguments, the workload kit
	// first. Each reference is the reference of the source, or the
	// reference with the digest of the lock when the kit store of the
	// target does not have the reference of the source at that digest.
	refs []kits.RefArgs
	// agent is the agent under mixin kits, or "". refs then has its base
	// first (kit_base.go). def is its agent file on this host, or nil.
	agent string
	def   *agentdef.Definition
	// digests are the digests of the lock, in the order of refs.
	digests []string
	// pull are the references of refs that the import pulls first.
	pull []string
	// reject are the types to turn off, in short form, sorted.
	reject []string
	// surface is the SHA-256 of the surface on the source, or "".
	surface string
	// phase is the kit phase on the source.
	phase string
	// private are the argument values. No message repeats them.
	private []string
	// fork tells that the kits are of a fork (fork.go), which is on the
	// same host as its source. The new sandbox then has the kit options
	// opts, and the permissions of approved need no new approval.
	fork     bool
	opts     *KitOptions
	approved *spec.Surface
}

// surfaceSHA256 returns the SHA-256 of the JSON form of s, in hex.
func surfaceSHA256(s spec.Surface) string {
	data, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// validKitDigest tells if d is a kit digest: "sha256:" and 64, or
// "sha512:" and 128, lower-case hex digits.
func validKitDigest(d string) bool {
	alg, h, ok := strings.Cut(d, ":")
	switch {
	case !ok:
		return false
	case alg == "sha256" && len(h) == 64, alg == "sha512" && len(h) == 128:
		return strings.Trim(h, "0123456789abcdef") == ""
	}
	return false
}

// validSurfaceSHA tells if s is empty or 64 lower-case hex digits.
func validSurfaceSHA(s string) bool {
	return s == "" || len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

// kitExtension returns the kit extension of the manifest of the kit
// sandbox e. The caller has the snapshot sb.
func (m *manager) kitExtension(e *entry, sb *Sandbox) (*move.KitExtension, *Error) {
	m.mu.Lock()
	st := e.kit
	m.mu.Unlock()
	if st == nil {
		return nil, newError(CodeConflict, kitRecreateHint(sb.Name), "the kit state of sandbox %s is missing or not valid", sb.Name)
	}
	ext := &move.KitExtension{
		Lock:          string(st.LockJSON),
		SurfaceSHA256: surfaceSHA256(st.Surface),
		Rejected:      slices.Clone(st.Rejected),
		Phase:         st.Phase,
	}
	for _, r := range st.Refs {
		kr := move.KitRef{Ref: r.Ref}
		if len(r.Args) > 0 {
			kr.Args = make(map[string]string, len(r.Args))
			for k, v := range r.Args {
				kr.Args[k] = v
			}
		}
		ext.Refs = append(ext.Refs, kr)
	}
	return ext, nil
}

// lockedKits returns the digest of each kit of refs in the lock l, in the
// order of refs. Each reference must have one entry in the lock, and the
// lock must have no other entry.
func lockedKits(l *resolve.Lock, refs []kits.RefArgs) ([]string, *Error) {
	const hint = "Export the sandbox again."
	if l == nil || len(l.Kits) != len(refs) {
		return nil, errInvalid(hint, "the kit lock of the bundle does not have the kits of the sandbox")
	}
	out := make([]string, len(refs))
	for i, r := range refs {
		n := 0
		for _, k := range l.Kits {
			if k.Reference != r.Ref {
				continue
			}
			n++
			if len(k.Digest) > maxKitDigest || !validKitDigest(k.Digest) {
				return nil, errInvalid(hint, "the kit lock of the bundle has a digest that is not valid")
			}
			out[i] = k.Digest
		}
		if n != 1 {
			return nil, errInvalid(hint, "the kit lock of the bundle does not have the kits of the sandbox")
		}
	}
	return out, nil
}

// kitRefDigest returns the digest that the reference ref of the kit t
// resolved to.
func kitRefDigest(t *templates.Template, ref string) string {
	if t.Kit != nil {
		if d := t.Kit.Indexes[ref]; d != "" {
			return d
		}
	}
	return t.Digest
}

// storedKitAt tells if the kit store has the kit reference ref at the
// digest d.
func (m *manager) storedKitAt(ref, d string) bool {
	t, err := m.tpl.FindKit(ref)
	return err == nil && kitRefDigest(t, ref) == d
}

// storedDigest tells if the kit store has a kit with the digest d.
func (m *manager) storedDigest(d string) bool {
	_, err := m.tpl.FindKit(d)
	return err == nil
}

// maxRefText is the longest kit reference in the text of a plan. It
// keeps a registry reference with its digest in one piece.
const maxRefText = 200

// refsText returns the kit references refs for a message: clean, and at
// most maxListed of them.
func refsText(refs []string) string {
	out := make([]string, 0, min(len(refs), maxListed+1))
	for i, r := range refs {
		if i == maxListed {
			out = append(out, "and "+strconv.Itoa(len(refs)-maxListed)+" more")
			break
		}
		out = append(out, cleanText(r, maxRefText))
	}
	return strings.Join(out, ", ")
}

// pathsText returns the guest paths for a message: the argument values
// replaced, clean, and at most maxListed of them.
func pathsText(paths, private []string) string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, redactText(p, private))
	}
	return listNames(out)
}

// planKits checks the kit extension ext of a manifest for the import of
// the sandbox name with the backend backendName, which is empty when the
// plan has no backend. It adds the problems and
// the warnings of the kits to pl. The error is for an extension that the
// target refuses whatever the state of the host. The spec is nil when
// the plan has a problem of the kits.
func (m *manager) planKits(ctx context.Context, pl *planner, ext *move.KitExtension, name, backendName string) (*moveKitSpec, error) {
	const hint = "Export the sandbox again."
	refs := make([]kits.RefArgs, 0, len(ext.Refs))
	agent := ""
	var def *agentdef.Definition
	for i, r := range ext.Refs {
		if i == 0 && kits.IsAgentRef(r.Ref) && len(r.Args) == 0 {
			if agent = kits.AgentOf([]kits.RefArgs{{Ref: r.Ref}}); r.Ref != kits.AgentRef(agent) {
				return nil, errInvalid(hint, "the kit extension of the bundle has an agent that is not valid")
			}
			var xerr *Error
			if _, def, xerr = m.resolveAgent(agent); xerr != nil {
				return nil, xerr
			}
			continue
		}
		refs = append(refs, kits.RefArgs{Ref: r.Ref, Args: r.Args})
	}
	oc := m.orgConstraints()
	kr, xerr := checkKitRequest(oc, refs, ext.Rejected, nil)
	if xerr != nil {
		return nil, xerr
	}
	switch ext.Phase {
	case "", kits.PhaseInstall, kits.PhaseRuntime:
	default:
		return nil, errInvalid(hint, "the kit extension of the bundle has an unknown phase")
	}
	if !validSurfaceSHA(ext.SurfaceSHA256) {
		return nil, errInvalid(hint, "the kit extension of the bundle has a surface digest that is not valid")
	}
	lock, err := resolve.ParseLock([]byte(ext.Lock))
	if err != nil {
		// The text of the error can hold argument values.
		return nil, errInvalid(hint, "the kit lock of the bundle is not valid")
	}
	all := kr.refs
	if agent != "" {
		all = append([]kits.RefArgs{{Ref: kits.AgentRef(agent)}}, all...)
	}
	digests, xerr := lockedKits(lock, all)
	if xerr != nil {
		return nil, xerr
	}
	ks := &moveKitSpec{agent: agent, def: def, digests: digests, reject: kr.reject, surface: ext.SurfaceSHA256, phase: ext.Phase}
	for _, r := range kr.refs {
		for _, v := range r.Args {
			ks.private = append(ks.private, v)
		}
	}

	// The kits in the kit store of this host.
	var pinned, missing []string
	for i, r := range all {
		if kits.IsAgentRef(r.Ref) {
			// The image of the bundle has the template of the agent.
			ks.refs = append(ks.refs, r)
			continue
		}
		d := digests[i]
		ref, err := kits.ParseRef(r.Ref)
		if err != nil {
			return nil, kitRequestError(err)
		}
		use := r.Ref
		switch {
		case ref.Kind == kits.RefLayout:
			if !m.storedKitAt(r.Ref, d) {
				missing = append(missing, r.Ref)
				pl.problem(ProblemKitMissing, "Copy the OCI layout to the same path on this host, then run: sandpit kit pull "+cleanText(r.Ref, 512),
					"the kit %s is an OCI layout on the source host, and the kit store of this host does not have it", cleanText(r.Ref, 512))
				continue
			}
		case ref.Kind != kits.RefRegistry:
			return nil, errInvalid(hint, "the kit %s of the bundle is a folder", cleanText(r.Ref, 512))
		case ref.Digest != "":
			if ref.Digest != d {
				return nil, errInvalid(hint, "the kit %s of the bundle does not have the digest of its lock", cleanText(r.Ref, 512))
			}
		case !m.storedKitAt(r.Ref, d):
			use = ref.Repository + "@" + d
			pinned = append(pinned, r.Ref)
		}
		if !m.storedDigest(d) {
			if strings.HasPrefix(use, kits.BuildRepository+"/") {
				missing = append(missing, r.Ref)
				pl.problem(ProblemKitMissing, "Build the kit on this host with: sandpit kit build, then try again.",
					"the kit %s was built on the source host, and the kit store of this host does not have it", cleanText(r.Ref, 512))
				continue
			}
			ks.pull = append(ks.pull, use)
		}
		ks.refs = append(ks.refs, kits.RefArgs{Ref: use, Args: r.Args})
	}
	if xerr := checkOrgKitRefs(oc, refRefs(ks.refs), ""); xerr != nil {
		return nil, xerr
	}
	if len(pinned) > 0 {
		pl.warn("These kits keep the version of the source host, by digest: %s. To use a tag again, run: sandpit recreate %s --kit REF",
			refsText(pinned), name)
	}
	if len(ks.pull) > 0 {
		pl.warn("The import pulls these kits by digest: %s. It checks their permissions after the pull, and asks you to approve each permission that no grant on this host covers.",
			refsText(ks.pull))
	}
	m.kitMoveWarnings(pl, lock, name, ks.private)
	if len(missing) > 0 {
		return nil, nil
	}
	// The grant check composes the kits with the capabilities of the
	// backend. When the plan has no backend, it has the problem of the
	// backend, and the import does not run.
	if len(ks.pull) == 0 && backendName != "" {
		if xerr := m.planKitGrant(ctx, pl, ks, backendName); xerr != nil {
			return nil, xerr
		}
	}
	return ks, nil
}

// kitStoragePaths returns the guest paths of the kit volumes and of the host
// mounts in the permissions of a lock.
func kitStoragePaths(lock *resolve.Lock) (volumes, hostMounts []string) {
	for _, k := range lock.Kits {
		for _, p := range k.Permissions.StoragePaths {
			// The Docker storage of dockerd@1 is on the sandbox disk.
			if p != spec.DockerStoragePath {
				volumes = append(volumes, p)
			}
		}
		hostMounts = append(hostMounts, k.Permissions.HostMountPaths...)
	}
	slices.Sort(volumes)
	slices.Sort(hostMounts)
	return slices.Compact(volumes), slices.Compact(hostMounts)
}

// kitMoveWarnings adds the warnings about the kit storage and the kit
// options to pl. The paths come from the permissions of the lock.
func (m *manager) kitMoveWarnings(pl *planner, lock *resolve.Lock, name string, private []string) {
	volumes, hostMounts := kitStoragePaths(lock)
	if len(volumes) > 0 {
		pl.warn("Kit volumes do not move. Their data stays on the source host, and the sandbox gets empty volumes here: %s.", pathsText(volumes, private))
	}
	if kept := m.retainedVolumes(name, volumes, private); len(kept) > 0 {
		pl.warn("This host keeps volumes of an earlier sandbox named %s. The sandbox gets them again, with their data: %s.", name, retainedText(kept))
	}
	if len(hostMounts) > 0 {
		pl.warn("Kit host-mount folders do not move. The sandbox gets the folders of this host for the same kits: %s.", pathsText(hostMounts, private))
	}
	pl.warn("Kit options do not move, for example the host files of the SSH agent or the Git identity. The sandbox uses the default kit options on this host.")
}

// planKitGrant composes the kits of ks from the kit store with the
// selection of the backend backendName, as the import does. It checks the
// digests, the organisation policy and the grant of this host, and adds
// the problem or the warning of the grant to pl.
func (m *manager) planKitGrant(ctx context.Context, pl *planner, ks *moveKitSpec, backendName string) *Error {
	store := m.tpl.KitSource(templates.KitSourceOptions{})
	defer store.Close()
	src, xerr := ks.source(store)
	if xerr != nil {
		return xerr
	}
	sb := &Sandbox{Backend: backendName}
	sel, err := kits.NewSelector(ks.reject)
	if err != nil {
		return kitRequestError(err)
	}
	m.backendKitClaims(ctx, sb, sel)
	wl, _ := kits.PeekWorkload(ctx, ks.refs, src)
	c, err := kits.Compose(ctx, ks.refs, kits.ComposeOptions{Source: src, Selector: sel, Env: kitPlanEnv(sel, wl)})
	if err != nil {
		return asError(kitError(err, CodeUnavailable, ""), CodeUnavailable)
	}
	if xerr := ks.checkDigests(c); xerr != nil {
		return xerr
	}
	if xerr := checkOrgKitTypes(m.orgConstraints(), selectedTypes(c), ""); xerr != nil {
		return xerr
	}
	var grant *kits.Grant
	if m.kitGrants != nil {
		if grant, err = m.kitGrants.For(c); err != nil {
			return asError(grantKitError(err), CodeConflict)
		}
	}
	plan, err := kits.NewPlan(kits.PlanInput{Composition: c, Grant: grant.SurfacePtr()})
	if err != nil {
		return asError(grantKitError(err), CodeInvalid)
	}
	if !ks.sameSurface(c) {
		pl.warn("The kits have other permissions on this host than on the source host, for example because this host supports other capabilities. The install phase of the kits runs again at the first start.")
	}
	switch {
	case !plan.NeedsApproval():
	case m.kitApprovalsOn():
		pl.warn("The kits ask for %s that no grant on this host covers. The import asks you to approve them.", permissionCount(len(plan.Widenings)))
	default:
		pl.problem(ProblemKitApprovalRequired, kitGrantHint(c),
			"the kits ask for %s that no grant on this host covers, and approvals are off", permissionCount(len(plan.Widenings)))
	}
	return nil
}

// checkDigests checks that each kit of c has the digest of the lock of
// the source.
func (ks *moveKitSpec) checkDigests(c *kits.Composition) *Error {
	got := map[string]string{}
	for _, k := range c.Kits {
		if k != nil {
			got[k.Reference] = k.Digest
		}
	}
	for i, r := range ks.refs {
		if got[r.Ref] != ks.digests[i] && !kits.IsAgentRef(r.Ref) {
			return newError(CodeConflict, "Pull the kit again on this host, or export the sandbox again.",
				"the kit %s on this host is not the kit of the source host", cleanText(r.Ref, 512))
		}
	}
	return nil
}

// source returns src with the base of the agent, or src with a workload
// kit. The base has no layer: the import does not compose the image.
func (ks *moveKitSpec) source(src kits.Source) (kits.Source, *Error) {
	if ks.agent == "" {
		return src, nil
	}
	st, xerr := planBase(ks.agent, ks.def)
	if xerr != nil {
		return nil, xerr
	}
	return kits.WithBase(src, kits.AgentRef(ks.agent), st), nil
}

// sameSurface tells if c has the permission surface of the source.
func (ks *moveKitSpec) sameSurface(c *kits.Composition) bool {
	return ks.surface != "" && surfaceSHA256(c.Surface) == ks.surface
}

// composeMovedKits is the first kit step of the import of the kit sandbox
// e: it pulls the kits that the kit store does not have, composes the
// kits, checks them against the lock and the organisation policy, and
// asks the user to approve the permissions that the grant of this host
// does not cover. The caller holds the operation lock of e, and ctx ends
// on a forced remove of e.
func (m *manager) composeMovedKits(ctx context.Context, e *entry, ks *moveKitSpec, progress func(string)) (*composed, error) {
	sb, _ := m.snapshot(e)
	if len(ks.pull) > 0 {
		pctx, cancel := context.WithTimeout(ctx, m.pullTimeout)
		for _, ref := range ks.pull {
			progress("pulling the kit " + ref)
			if _, err := m.tpl.PullKit(pctx, ref, progress); err != nil {
				cancel()
				if errors.Is(pctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
					return nil, newError(CodeUnavailable, "Check the network and the registry, then try again.",
						"the pull of the kit %s did not finish in %s", ref, m.pullTimeout)
				}
				return nil, movedKitError(ctx, kitError(err, CodeUnavailable, ref))
			}
		}
		cancel()
	}
	src := m.tpl.KitSource(templates.KitSourceOptions{})
	defer src.Close()
	rec := &recordingSource{src: src, got: map[string]*kits.Stored{}}
	from, xerr := ks.source(rec)
	if xerr != nil {
		return nil, xerr
	}
	if ks.agent != "" && ks.agent != sb.Agent {
		return nil, errInvalid("Export the sandbox again.", "the kits of the bundle are for the agent %s, and the sandbox has the agent %s", ks.agent, sb.Agent)
	}
	wl, _ := kits.PeekWorkload(ctx, ks.refs, from)
	compose := func(ctx context.Context, reject []string) (*kits.Composition, error) {
		sel, err := kits.NewSelector(reject)
		if err != nil {
			return nil, err
		}
		m.backendKitClaims(ctx, sb, sel)
		env := kitComposeEnv(sb, sel, wl)
		if ks.agent != "" {
			env["HOME"] = agentHome
		}
		var withheld map[string]string
		if ks.fork {
			withheld = m.kitHostClaims(ctx, sb, ks.opts, sel)
		}
		c, err := kits.Compose(ctx, ks.refs, kits.ComposeOptions{Source: from, Selector: sel, VerifyLayers: true, Env: env})
		return c, kitHostError(err, withheld)
	}
	progress("composing the kits")
	c, err := compose(ctx, ks.reject)
	if err != nil {
		return nil, movedKitError(ctx, kitError(err, CodeUnavailable, firstMissing(ks.refs, rec)))
	}
	if xerr := ks.checkDigests(c); xerr != nil {
		return nil, xerr
	}
	oc := m.orgConstraints()
	if xerr := checkOrgKitRefs(oc, refRefs(c.Refs), ""); xerr != nil {
		return nil, xerr
	}
	if xerr := checkOrgKitTypes(oc, selectedTypes(c), ""); xerr != nil {
		return nil, xerr
	}
	if ks.approved != nil && len(spec.DiffWidenings(*ks.approved, c.Surface)) == 0 {
		plan, err := kits.NewPlan(kits.PlanInput{Composition: c, Grant: ks.approved, Published: rec.published()})
		if err != nil {
			return nil, grantKitError(err)
		}
		return &composed{comp: c, plan: plan}, nil
	}
	recompose := func(ctx context.Context, reject []string) (*kits.Composition, error) {
		return compose(ctx, append(slices.Clone(ks.reject), reject...))
	}
	appr, err := m.approveKitsWith(ctx, sb.Name, c, rec.published(), recompose)
	if err != nil {
		return nil, movedKitError(ctx, err)
	}
	c = appr.Composition
	if xerr := ks.checkDigests(c); xerr != nil {
		return nil, xerr
	}
	if xerr := checkOrgKitTypes(oc, selectedTypes(c), ""); xerr != nil {
		return nil, xerr
	}
	return &composed{comp: c, plan: appr.Plan, asked: appr.Asked}, nil
}

// movedKitError maps an error of the kit step of an import: the end of
// ctx comes first.
func movedKitError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return moveTemplateError(ctx, ctx.Err())
	}
	return err
}

// createMovedKits is the second kit step of the import of the kit sandbox
// e, after its ports are published: the sandbox gets no Docker Engine
// unless its kits ask for dockerd@1, the handlers get the plan, and the
// sandbox gets its kit state. The sandbox keeps the kit phase of the
// source when the kits have the same permissions here. The caller holds
// the operation lock of e, and removes the sandbox when this fails.
func (m *manager) createMovedKits(ctx context.Context, e *entry, ks *moveKitSpec, cp *composed) error {
	snap, _ := m.snapshot(e)
	// As at a create with kits: only dockerd@1 turns the Docker Engine
	// on (kit_dockerd.go), unless the kits are mixins on a built-in agent.
	if err := setKitDocker(ctx, &kitCreate{m: m, e: e, sb: snap}, ks.agent != "" && m.baseDocker()); err != nil {
		return err
	}
	kr := &kitRequest{refs: cp.comp.Refs, reject: cp.comp.Rejected, opts: ks.opts}
	if err := m.createKits(ctx, e, snap, kr, cp); err != nil {
		return err
	}
	if ks.phase != "" && ks.sameSurface(cp.comp) {
		if err := m.setKitPhase(e, ks.phase); err != nil {
			return err
		}
	}
	return nil
}

// retainedText returns the kept volumes for a message: the guest path and
// the disk space of each one.
func retainedText(vols []RetainedVolume) string {
	out := make([]string, 0, len(vols))
	for _, v := range vols {
		s := v.Path
		if v.UsedBytes >= 0 {
			s += " (" + formatSize(v.UsedBytes) + ")"
		}
		out = append(out, s)
	}
	return listNames(out)
}
