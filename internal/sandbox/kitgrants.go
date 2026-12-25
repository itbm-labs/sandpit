package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// maxAcceptTypes limits the accept list of a KitGrantRequest, as the API
// does (KitGrantRequest.accept, maxItems).
const maxAcceptTypes = 128

// KitAsker asks the user to approve the permissions of kits. The daemon
// gives approvals.Manager.AskKit.
type KitAsker func(ctx context.Context, req approvals.Request) (approvals.KitAnswer, error)

// KitGrantRequest asks PutKitGrant to store a grant.
type KitGrantRequest struct {
	// Kits are the workload kit first, then the mixin kits, with their
	// arguments.
	Kits []kits.RefArgs
	// Reject are the optional capability types to turn off.
	Reject []string
	// Agent is the built-in agent of the grant when no kit is a workload
	// kit. Empty means the shell.
	Agent string
	// Accept are the capability types that the user saw and accepted.
	// Nil means no check. With a list, which can be empty, PutKitGrant
	// stores no grant when the surface of the kits needs a type that is
	// not in the list: the answer is CodeConflict.
	Accept []string
}

// PutKitGrant composes the kits of req and stores a grant for their
// permission surface, as the answer "always" to a kit approval does. A
// grant with the same identity is replaced. It returns the stored grant.
//
// The kits must be in the kit store, or be OCI layouts on the host.
func (m *Manager) PutKitGrant(ctx context.Context, req KitGrantRequest) (*kits.Grant, error) {
	return m.impl.putKitGrant(ctx, req)
}

func (m *manager) putKitGrant(ctx context.Context, req KitGrantRequest) (*kits.Grant, error) {
	if m.kitGrants == nil {
		return nil, newError(CodeUnavailable, "Start the daemon again.", "the kit grant store is not open")
	}
	refs, err := kits.NormaliseRefArgs(req.Kits)
	if err != nil {
		return nil, grantKitError(err)
	}
	sel, err := kits.NewSelector(req.Reject)
	if err != nil {
		return nil, grantKitError(err)
	}
	var accept map[string]bool
	if req.Accept != nil {
		if accept, err = acceptTypes(req.Accept); err != nil {
			return nil, err
		}
	}
	src, err := m.grantSource(refs)
	if err != nil {
		return nil, err
	}
	refs, src, xerr := m.planAgentBase(ctx, refs, src, req.Agent)
	if xerr != nil {
		return nil, xerr
	}
	// The kit.env expansion needs facts of the workload kit. A kit that
	// cannot load gives its error in Compose.
	wl, _ := kits.PeekWorkload(ctx, refs, src)
	c, err := kits.Compose(ctx, refs, kits.ComposeOptions{Source: src, Selector: sel, Env: kitPlanEnv(sel, wl)})
	if err != nil {
		return nil, grantKitError(err)
	}
	plan, err := kits.NewPlan(kits.PlanInput{Composition: c})
	if err != nil {
		return nil, grantKitError(err)
	}
	if accept != nil {
		if missing := missingTypes(plan.Widenings, accept); len(missing) > 0 {
			return nil, &Error{
				Code:    CodeConflict,
				Message: cleanText(fmt.Sprintf("the kits need capability types that are not in the accept list: %s", strings.Join(missing, ", ")), maxErrText),
				Hint:    "Inspect the kits again, and check the new capabilities.",
			}
		}
	}
	g, err := kits.NewGrant(c, time.Now())
	if err != nil {
		return nil, grantKitError(err)
	}
	stored, err := m.kitGrants.Put(g)
	if err != nil {
		return nil, grantKitError(err)
	}
	// The log has the repositories only, never the surface.
	m.log.Info("kit grant stored", "id", stored.ID, "identity", stored.Identity, "widenings", len(plan.Widenings))
	return &stored, nil
}

// grantSource returns the source of the kits refs. The kit store of the
// manager gives the kits when it has a kitSource method. Without it, only
// OCI layouts on the host are a source, and a registry reference gives
// CodeNotFound.
func (m *manager) grantSource(refs []kits.RefArgs) (kits.Source, error) {
	if s, ok := any(m).(interface{ kitSource() kits.Source }); ok {
		if src := s.kitSource(); src != nil {
			return src, nil
		}
	}
	for _, r := range refs {
		if !strings.HasPrefix(r.Ref, kits.PrefixLayout) {
			return nil, newError(CodeNotFound, "Pull the kit first with: sandpit kit pull "+r.Ref,
				"the kit %s is not in the kit store", r.Ref)
		}
	}
	return kits.NewLayoutSource(), nil
}

// acceptTypes returns the types of an accept list in short form.
func acceptTypes(types []string) (map[string]bool, error) {
	if len(types) > maxAcceptTypes {
		return nil, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
			Message: fmt.Sprintf("the accept list has %d types; the limit is %d", len(types), maxAcceptTypes)}
	}
	out := make(map[string]bool, len(types))
	for _, t := range types {
		full, err := kits.FullType(strings.TrimSpace(t))
		if err != nil {
			return nil, grantKitError(err)
		}
		out[kits.ShortType(full)] = true
	}
	return out, nil
}

// missingTypes returns the types of the widenings that are not in accept,
// sorted and without duplicates.
func missingTypes(ws []kits.Widening, accept map[string]bool) []string {
	var out []string
	for _, w := range ws {
		if w.Type != "" && !accept[w.Type] {
			out = append(out, w.Type)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// kitGrantSurface returns a copy of the surface of the stored grant of the
// kits of c, or nil when the store has no grant for them. InspectKit
// (kitstore.go) finds it with a type assertion, and compares the surface
// of the kits with it. A grant file that is not valid gives CodeConflict.
func (m *manager) kitGrantSurface(c *kits.Composition) (*spec.Surface, error) {
	if m.kitGrants == nil {
		return nil, nil
	}
	g, err := m.kitGrants.For(c)
	if err != nil {
		return nil, grantKitError(err)
	}
	return g.SurfacePtr(), nil
}

// grantKitError converts an error of package kits to an *Error. A kit that
// is not in the kit store or not on the host gives CodeNotFound. A
// *kits.Error keeps its reason. A grant file that is not valid gives
// CodeConflict.
func grantKitError(err error) error {
	var ke *kits.Error
	switch {
	case errors.Is(err, templates.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		msg := err.Error()
		if errors.As(err, &ke) {
			// Only the message of a *kits.Error is clean.
			msg = ke.Message
		}
		return &Error{Code: CodeNotFound, Message: cleanText(msg, maxErrText),
			Hint: "Check the kit references. Pull a registry kit first with: sandpit kit pull REF"}
	case errors.As(err, &ke):
		return &Error{Code: CodeInvalid, Message: cleanText(ke.Message, maxErrText), Reason: ke.Reason}
	case errors.Is(err, kits.ErrGrantFile):
		return &Error{Code: CodeConflict, Message: cleanText(err.Error(), maxErrText),
			Hint: "Remove the kit grant file, and approve the kits again."}
	}
	return asError(err, CodeInternal)
}

// kitApprovalsOn tells if the manager can ask the user to approve kits:
// approvals are on in the settings, the organisation policy does not turn
// them off, and the daemon gave a KitAsker. An organisation policy that is
// not valid or expired also turns them off.
func (m *manager) kitApprovalsOn() bool {
	if m.askKit == nil || !m.settings().Approvals.Enabled {
		return false
	}
	if m.pol != nil {
		if o := m.pol.Org(); o != nil {
			if o.State == policy.OrgInvalid || o.State == policy.OrgExpired || o.Approvals == policy.OrgApprovalsOff {
				return false
			}
		}
	}
	return true
}

// kitRecompose composes the kits again with more rejected types: the types
// of the answer to a kit approval.
type kitRecompose func(ctx context.Context, reject []string) (*kits.Composition, error)

// kitApproval is the result of approveKits.
type kitApproval struct {
	// Composition is the composition to apply. It is a new composition
	// when the answer turned off optional capabilities.
	Composition *kits.Composition
	// Plan is the plan of Composition against Grant.
	Plan *kits.Plan
	// Grant is the grant that covers Composition, or nil when the user
	// approved it once.
	Grant *kits.Grant
	// Asked tells that the user answered a kit approval.
	Asked bool
}

// approveKits checks the surface of c against the grant of its kits. When
// the grant covers it, approveKits returns at once. Else it asks a kit
// approval when kitApprovalsOn, or fails with CodeForbidden and the reason
// ReasonKitApprovalRequired.
//
// A deny or the timeout gives CodeForbidden. An allow with a reject list
// composes the kits again with recompose; the new surface must not be
// wider than the approved one. With recompose nil, the approval offers no
// optional capability to turn off. The answer "always" stores a grant. A
// store that fails is logged, and the approval still applies.
//
// No error or log holds a widening, because a surface can hold argument
// values.
func (m *manager) approveKits(ctx context.Context, sandbox string, c *kits.Composition, recompose kitRecompose) (*kitApproval, error) {
	return m.approveKitsWith(ctx, sandbox, c, nil, recompose)
}

// approveKitsWith is approveKits with the published descriptors of the
// kits (kits.PlanInput.Published), so that the plan can reject the
// optional members of a kit.
func (m *manager) approveKitsWith(ctx context.Context, sandbox string, c *kits.Composition, published map[string][]byte, recompose kitRecompose) (*kitApproval, error) {
	var grant *kits.Grant
	if m.kitGrants != nil {
		g, err := m.kitGrants.For(c)
		if err != nil {
			return nil, grantKitError(err)
		}
		grant = g
	}
	plan, err := kits.NewPlan(kits.PlanInput{Composition: c, Grant: grant.SurfacePtr(), Published: published})
	if err != nil {
		return nil, grantKitError(err)
	}
	if !plan.NeedsApproval() {
		return &kitApproval{Composition: c, Plan: plan, Grant: grant}, nil
	}
	if !m.kitApprovalsOn() {
		return nil, kitApprovalRequired(c, len(plan.Widenings))
	}
	req := kitApprovalRequest(plan, c, recompose != nil)
	req.Retained = m.kitRetained(sandbox, c)
	ans, err := m.askKit(ctx, approvals.Request{Kind: approvals.KindKit, Sandbox: sandbox, Kit: req})
	switch {
	case errors.Is(err, approvals.ErrTooManyPending):
		return nil, newError(CodeUnavailable, "Answer the approvals that wait with: sandpit approvals",
			"too many approvals wait for sandbox %s", sandbox)
	case errors.Is(err, approvals.ErrInvalidKitRequest):
		return nil, &Error{Code: CodeInternal, Message: "the kit approval request is not valid"}
	case err != nil:
		return nil, asError(err, CodeUnavailable)
	}
	m.log.Info("kit approval answered", "sandbox", sandbox, "identity", req.Identity,
		"decision", string(ans.Decision), "scope", ans.Scope, "rejected", len(ans.Reject))
	if ans.Decision != policy.Allow {
		return nil, &Error{
			Code:    CodeForbidden,
			Reason:  ReasonKitApprovalRequired,
			Message: "the user did not approve the permissions of the kits",
			Hint:    kitGrantHint(c),
		}
	}
	out := &kitApproval{Composition: c, Plan: plan, Asked: true}
	if len(ans.Reject) > 0 {
		if recompose == nil {
			return nil, &Error{Code: CodeInternal, Message: "the answer turns off capabilities, but the kits cannot be composed again"}
		}
		next, err := recompose(ctx, ans.Reject)
		if err != nil {
			return nil, grantKitError(err)
		}
		// Fail closed: the user approved the surface of c. A new
		// composition must not ask for more.
		if len(spec.DiffWidenings(c.Surface, next.Surface)) > 0 {
			return nil, &Error{
				Code:    CodeConflict,
				Reason:  ReasonKitApprovalRequired,
				Message: "the kits ask for more permissions after the capabilities were turned off",
				Hint:    "Try again, and check the permissions of the kits.",
			}
		}
		nextPlan, err := kits.NewPlan(kits.PlanInput{Composition: next, Grant: grant.SurfacePtr(), Published: published})
		if err != nil {
			return nil, grantKitError(err)
		}
		out.Composition, out.Plan = next, nextPlan
	}
	if ans.Scope == approvals.ScopeAlways && m.kitGrants != nil {
		g, err := kits.NewGrant(out.Composition, time.Now())
		if err == nil {
			g, err = m.kitGrants.Put(g)
		}
		if err != nil {
			m.log.Warn("store the kit grant", "sandbox", sandbox, "error", cleanText(err.Error(), maxErrText))
		} else {
			out.Grant = &g
		}
	}
	return out, nil
}

// kitApprovalRequired is the error for kits that need an approval when
// nobody can answer one.
func kitApprovalRequired(c *kits.Composition, widenings int) *Error {
	return &Error{
		Code:    CodeForbidden,
		Reason:  ReasonKitApprovalRequired,
		Message: fmt.Sprintf("the kits ask for %s that no grant covers, and approvals are off", permissionCount(widenings)),
		Hint:    kitGrantHint(c),
	}
}

// permissionCount returns a number of permissions as text, for example
// "1 permission".
func permissionCount(n int) string {
	return fmt.Sprintf("%d %s", n, plural(int64(n), "permission", "permissions"))
}

// kitGrantHint tells the command that stores a grant for the kits of c.
func kitGrantHint(c *kits.Composition) string {
	cmd := "sandpit kit grant "
	if agent := kits.AgentOf(c.Refs); agent != "" {
		cmd += "--agent " + agent + " "
	}
	return cleanText("Check the permissions, and approve the kits with: "+cmd+strings.Join(refRefs(kits.UserRefs(c.Refs)), " "), maxErrText)
}

// kitApprovalRequest makes the kit request of an approval from the plan of
// c. With canReject, it lists the optional capabilities that an answer can
// turn off: a type is in the list only when each selected capability of
// the type is optional. The approvals manager cleans the text.
func kitApprovalRequest(plan *kits.Plan, c *kits.Composition, canReject bool) *approvals.KitRequest {
	req := &approvals.KitRequest{Identity: kits.DisplayIdentity(kits.CompositionKits(c))}
	for _, k := range plan.Kits {
		if k.Kind == spec.KindWorkload {
			req.DisplayName = k.DisplayName
			break
		}
	}
	req.Refs = append(req.Refs, refRefs(kits.UserRefs(c.Refs))...)
	for _, w := range plan.Widenings {
		req.Widenings = append(req.Widenings, approvals.KitWidening{Kind: w.Kind, Type: w.Type, Detail: w.Detail, Warning: w.Warning})
	}
	if !canReject {
		return req
	}
	optional := map[string]bool{}
	for _, pc := range plan.Capabilities {
		if !pc.Selected || pc.Type == "" {
			continue
		}
		if seen, ok := optional[pc.Type]; ok {
			optional[pc.Type] = seen && pc.Optional
		} else {
			optional[pc.Type] = pc.Optional
		}
	}
	for _, pc := range plan.Capabilities {
		if pc.Selected && pc.Type != "" && optional[pc.Type] {
			req.Optional = append(req.Optional, approvals.KitCapability{
				Type: pc.Type, Name: pc.Name, Kit: pc.Kit, Group: pc.Group, Description: pc.Description,
			})
		}
	}
	return req
}
