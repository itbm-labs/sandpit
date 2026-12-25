package sandbox

import (
	"context"
	"errors"
	"path"
	goruntime "runtime"
	"slices"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Mixin kits on a built-in agent.
//
// When no kit of a request is a workload kit, the template of the agent of
// the request takes the place of the workload kit (package kits, agent
// bases). The manager knows the kind of a kit only after the pull, so
// composeKits decides it (kitBaseOf). The sandbox then stays a sandbox of
// the built-in agent: it keeps the network rules, the preset, the
// credentials, the Git identity, the agent configuration and the Docker
// Engine that it has with no kits. The kits only add to it:
//
//   - The composed image is the template and the layers of the kits.
//   - The network rules of the kits add to the other rules
//     (policy.Engine.AddKitRules).
//   - The agent session runs the command of the agent, with no kit
//     confinement (applyKitBase). The interactive command and the image
//     user of a kit do not apply.
//
// The permissions of the kits need an approval or a grant, as with a
// workload kit. The agent base has no permission of its own.

// KitBase is the agent template under the mixin kits of a sandbox.
type KitBase struct {
	// Template is the template that the user gave at the create, or "" for
	// the template of the settings. A recreate uses it again.
	Template string `json:"template,omitempty"`
	// BaseImage is the base image that the user gave at the create, or "".
	BaseImage string `json:"base_image,omitempty"`
	// Ref and Digest are the template of the last create or recreate. They
	// are empty after a move to this host.
	Ref    string `json:"ref,omitempty"`
	Digest string `json:"digest,omitempty"`
}

// clone returns a copy of b, or nil.
func (b *KitBase) clone() *KitBase {
	if b == nil {
		return nil
	}
	return new(*b)
}

// check checks the base of a state file.
func (b *KitBase) check() error {
	if b != nil && len(b.Template)+len(b.BaseImage)+len(b.Ref)+len(b.Digest) > 4096 {
		return errors.New("the agent template of the kit summary is too long")
	}
	return nil
}

// OnAgent tells if the kits of k are mixins on the template of a built-in
// agent. k can be nil.
func (k *KitSummary) OnAgent() bool { return k != nil && k.Base != nil }

// hasWorkloadKit tells if a kit gives the workload of the sandbox, and not
// the built-in agent.
func hasWorkloadKit(sb *Sandbox) bool { return sb.Kit != nil && sb.Kit.Base == nil }

// kitBaseRequest is the agent template that a create or a recreate uses
// when no kit is a workload kit.
type kitBaseRequest struct {
	agent agents.Agent
	// template is the template that the user gave, or "", and image is the
	// base image (CreateRequest.BaseImage).
	template, image string
	// settings are the settings with the base image of the request.
	settings config.Settings
	// ref is the template, or "" when version gives it.
	ref     string
	version *agentVersion
	// err tells why there is no template. It counts only when no kit is a
	// workload kit.
	err *Error
}

// kitBase is the agent template of a composition. Release ends its lease.
type kitBase struct {
	*templates.KitBase
	ref      string
	warnings []string
}

// newKitBaseRequest finds the template of the agent as a create with no
// kits does. An error is in the result.
func (m *manager) newKitBaseRequest(ag agents.Agent, s config.Settings, template string, disp display.Size) *kitBaseRequest {
	ref, _, version, xerr := m.createTemplate(ag, s, template, disp)
	if xerr == nil && version == nil {
		xerr = m.checkOfficial(ref)
	}
	return &kitBaseRequest{agent: ag, template: template, settings: s, ref: ref, version: version, err: xerr}
}

// kitBaseOf returns the agent template for the kits of kr, or nil when a
// kit is a workload kit. rec has the kits.
func (m *manager) kitBaseOf(ctx context.Context, e *entry, kr *kitRequest, rec kits.Source, progress func(string)) (*kitBase, error) {
	if kr.base == nil {
		return nil, nil
	}
	sb, _ := m.snapshot(e)
	only, err := kits.OnlyMixins(ctx, kr.refs, rec)
	if err != nil {
		// The composition gives the same error with its hint.
		return nil, nil
	}
	if !only {
		if sb.Kit.OnAgent() {
			return nil, newError(CodeConflict, "Make a new sandbox with the workload kit.",
				"sandbox %s has the template of the agent %s under its kits, so a workload kit cannot replace it", sb.Name, sb.Agent)
		}
		if kr.base.template != "" {
			return nil, errInvalid("Give a template with mixin kits only, or leave the template out.",
				"a sandbox with a workload kit cannot have a template: the image comes from the workload kit")
		}
		return nil, nil
	}
	if sb.Kit != nil && !sb.Kit.OnAgent() {
		return nil, newError(CodeConflict, "Give a workload kit, or make a new sandbox with the mixin kits.",
			"the workload of sandbox %s comes from a kit, so mixin kits alone cannot replace it", sb.Name)
	}
	if kr.base.err != nil {
		return nil, kr.base.err
	}
	req := kr.base
	p, notes, ok, err := m.personalTemplate(ctx, e, &personalRequest{agent: req.agent, settings: req.settings, template: req.template}, progress)
	if err != nil {
		return nil, err
	}
	if ok {
		if req = m.newKitBaseRequest(p.agent, p.settings, p.template, sb.Display); req.err != nil {
			return nil, req.err
		}
	}
	b := &kitBase{ref: req.ref, warnings: notes}
	if v := req.version; v != nil {
		var warning string
		if b.ref, warning, err = m.resolveVersion(ctx, e, v, progress); err != nil {
			return nil, err
		}
		if warning != "" {
			b.warnings = append(b.warnings, warning)
		}
	}
	got, release, err := m.resolveTemplate(ctx, e, b.ref, progress)
	if err != nil {
		return nil, err
	}
	defer release()
	if got.warning != "" && !got.stored {
		b.warnings = append(b.warnings, got.warning)
	}
	b.ref = got.ref
	if b.KitBase, err = m.tpl.KitBase(ctx, got.tpl.Digest); err != nil {
		return nil, newError(CodeUnavailable, "Get the template again: sandpit template pull "+cleanText(b.ref, 256),
			"cannot read the template %s for the kits: %s", cleanText(b.ref, 256), cleanText(err.Error(), maxErrText))
	}
	return b, nil
}

// stored returns the template as the workload of a composition.
func (b *kitBase) stored(agent string) (*kits.Stored, error) {
	manifest, err := kits.AgentManifest(b.Manifest, agent, templates.AgentVersion(b.Template.Config.Labels))
	if err != nil {
		return nil, err
	}
	return &kits.Stored{Digest: digest.FromBytes(manifest), Manifest: manifest, Image: kits.AgentRef(agent), Blob: b.Blob}, nil
}

// withAgentBase puts the base st of the agent before the mixin kits refs.
func withAgentBase(refs []kits.RefArgs, src kits.Source, agent string, st *kits.Stored) ([]kits.RefArgs, kits.Source) {
	ref := kits.AgentRef(agent)
	return append([]kits.RefArgs{{Ref: ref}}, refs...), kits.WithBase(src, ref, st)
}

// planShell is the agent of a plan with no agent. The shell provides
// nothing that a mixin for one agent needs, so the plan then fails.
const planShell = "shell"

// planAgentBase puts the base of the agent before refs when no kit is a
// workload kit, for a grant or an inspection: it needs no template. The
// agent "" is the shell. An error of a kit gives refs as they are, and the
// composition then gives the error.
func planAgentBase(ctx context.Context, refs []kits.RefArgs, src kits.Source, agent string) ([]kits.RefArgs, kits.Source, *Error) {
	for _, r := range refs {
		if kits.IsAgentRef(r.Ref) {
			return nil, nil, errAgentRef(r.Ref)
		}
	}
	only, err := kits.OnlyMixins(ctx, refs, src)
	if err != nil || !only {
		return refs, src, nil
	}
	if agent == "" {
		agent = planShell
	}
	ag, xerr := lookupAgent(agent)
	if xerr != nil {
		return nil, nil, xerr
	}
	st, err := kits.PlanBase(ag.Name, pinnedAgentVersion(ag.Name), goruntime.GOARCH)
	if err != nil {
		return nil, nil, asError(grantKitError(err), CodeInvalid)
	}
	refs, src = withAgentBase(refs, src, ag.Name, st)
	return refs, src, nil
}

// pinnedAgentVersion returns the version of the agent in its official
// template of this Sandpit version, or "".
func pinnedAgentVersion(agent string) string {
	tp, ok := officialtemplates.Lookup(agent)
	if !ok {
		return ""
	}
	return templateVersion(tp.Pinned())
}

// errAgentRef is the error for a user that gives the reference of an agent
// base.
func errAgentRef(ref string) *Error {
	return &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
		Message: "the kit reference " + cleanText(ref, 256) + " is for the internal use of Sandpit",
		Hint:    "Give only the mixin kits. The agent of the sandbox takes the place of the workload kit."}
}

// onAgentBase tells if the workload of c is a built-in agent.
func onAgentBase(c *kits.Composition) bool {
	return c != nil && slices.ContainsFunc(c.Refs, func(r kits.RefArgs) bool { return kits.IsAgentRef(r.Ref) })
}

// applyKitBase changes the guest config of the kits for a built-in agent:
// the agent runs as the agent user with no kit confinement, as in a sandbox
// with no kits.
func applyKitBase(cfg *guestproto.KitConfig) {
	cfg.AgentBase = true
	cfg.ImageUser, cfg.User = false, ""
	cfg.Confine = guestproto.KitConfine{}
	cfg.Interactive = nil
}

// baseDocker tells if a sandbox of a built-in agent has the Docker Engine.
func (m *manager) baseDocker() bool {
	return m.settings().DockerEnabled() && m.orgConstraints().DockerAllowed()
}

// useKitBase gives the new sandbox e the settings of a sandbox of a built-in
// agent when the kits of cp are mixins on its template. A sandbox with a
// workload kit cannot have the agent configuration of the user.
func (m *manager) useKitBase(e *entry, p *createPlan, cp *composed) error {
	sb, _ := m.snapshot(e)
	if cp.base == nil {
		if sb.AgentConfig != nil && *sb.AgentConfig {
			return errKitAgentConfig()
		}
		return nil
	}
	docker := m.baseDocker()
	if docker && usesBaseDisk(p.drv) {
		if xerr := checkDockerDir(sb.Mounts, sb.Shadows); xerr != nil {
			return xerr
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e.sb.Docker = &docker
	if docker && p.kits.dockerLimited && !slices.Contains(e.sb.Limited, featureDocker) {
		e.sb.Limited = append(slices.Clone(e.sb.Limited), featureDocker)
	}
	return nil
}

// baseSummary returns the base of the kit summary for the composition cp of
// kr, or nil with a workload kit. An import has no template of the agent:
// the composed image came with the bundle.
func (kr *kitRequest) baseSummary(cp *composed) *KitBase {
	switch {
	case !onAgentBase(cp.comp):
		return nil
	case cp.base == nil:
		return &KitBase{}
	}
	return &KitBase{Template: kr.base.template, BaseImage: kr.base.image, Ref: cp.base.ref, Digest: cp.base.Template.Digest}
}

// onAgent tells if the workload of the kit state st is a built-in agent.
func onAgent(st *kits.KitState) bool { return kits.AgentOf(st.Refs) != "" }

// recreateBase returns the template of the agent for a recreate of sb: the
// template that the user gave at the create, else the one of the settings
// now.
func (m *manager) recreateBase(sb *Sandbox) *kitBaseRequest {
	ag, xerr := lookupAgent(sb.Agent)
	if xerr != nil {
		return &kitBaseRequest{err: xerr}
	}
	template, image := "", ""
	if sb.Kit.OnAgent() {
		template, image = sb.Kit.Base.Template, sb.Kit.Base.BaseImage
	}
	s, xerr := m.withBaseImage(m.settings(), ag.Name, image, template)
	if xerr != nil {
		return &kitBaseRequest{err: xerr}
	}
	r := m.newKitBaseRequest(ag, s, template, sb.Display)
	r.image = image
	return r
}

// agentSkillFolder returns the skills folder of the built-in agent of sb, for
// the skills of mixin kits (agent-skill@1): the workload kit gives it in
// other kit sandboxes. The mode off keeps the skill store of the host out,
// because no kit asked for it.
func (m *manager) agentSkillFolder(sb *Sandbox) []spec.AgentSkillsCapability {
	ag, _ := agents.Lookup(sb.Agent)
	d, ok := agents.SkillFolder(ag)
	_, home, _, _ := m.agentIdentity(sb)
	if !ok || home == "" {
		return nil
	}
	return []spec.AgentSkillsCapability{{AgentSkills: spec.AgentSkills{Path: path.Join(home, d.Path), Mode: spec.SkillsOff}}}
}
