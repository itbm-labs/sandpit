package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kit grants and the kit approvals. A grant is the permission surface
// that the user accepted for a set of kits. The text of a grant and of a
// kit approval comes partly from the kits: the API sends it as data, and
// the log never holds it.

// KitGrantStore holds the kit grants (Options.KitGrants).
// *kits.GrantStore satisfies it. With nil, the list and the delete answer
// 503.
type KitGrantStore interface {
	// List returns the grants, sorted by identity.
	List() ([]kits.Grant, error)
	// Delete removes the grant with this ID and returns it, or returns
	// kits.ErrGrantNotFound.
	Delete(id string) (kits.Grant, error)
}

// kitGrantPutter is the part of the sandbox manager that composes kits and
// stores a grant. *sandbox.Manager has it. A manager without it makes
// putKitGrant answer 501.
type kitGrantPutter interface {
	PutKitGrant(ctx context.Context, req sandbox.KitGrantRequest) (*kits.Grant, error)
}

// grantIDLen is the length of a kit grant ID: hex digits.
const grantIDLen = 12

// ListKitGrants implements api.ServerInterface.
func (s *server) ListKitGrants(w http.ResponseWriter, r *http.Request) {
	if s.opts.KitGrants == nil {
		s.writeError(w, r, unavailable("the kit grant store is not available"))
		return
	}
	list, err := s.opts.KitGrants.List()
	if err != nil {
		s.writeError(w, r, kitGrantStoreError(err))
		return
	}
	out := api.KitGrantList{Items: make([]api.KitGrant, 0, len(list))}
	for _, g := range list {
		out.Items = append(out.Items, apiKitGrant(g))
	}
	writeJSON(w, http.StatusOK, out)
}

// PutKitGrant implements api.ServerInterface.
func (s *server) PutKitGrant(w http.ResponseWriter, r *http.Request, _ api.PutKitGrantParams) {
	var body api.KitGrantRequest
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	km, ok := m.(kitGrantPutter)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon cannot store kit grants"))
		return
	}
	req, err := kitGrantRequest(body)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	g, err := km.PutKitGrant(r.Context(), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiKitGrant(*g))
}

// kitGrantRequest checks the body of putKitGrant and converts it. The
// manager checks each reference, each argument and each type.
func kitGrantRequest(body api.KitGrantRequest) (sandbox.KitGrantRequest, error) {
	if len(body.Kits) == 0 {
		return sandbox.KitGrantRequest{}, invalid("kits must name at least one kit").withReason(sandbox.ReasonKitInvalid)
	}
	if len(body.Kits) > kits.MaxKits {
		return sandbox.KitGrantRequest{}, invalid("%d kits are given; the limit is %d", len(body.Kits), kits.MaxKits).withReason(sandbox.ReasonKitInvalid)
	}
	var req sandbox.KitGrantRequest
	for _, k := range body.Kits {
		ra := kits.RefArgs{Ref: k.Ref}
		if k.Args != nil && len(*k.Args) > 0 {
			ra.Args = make(map[string]string, len(*k.Args))
			for name, v := range *k.Args {
				ra.Args[name] = v
			}
		}
		req.Kits = append(req.Kits, ra)
	}
	if body.RejectCapabilities != nil {
		if len(*body.RejectCapabilities) > kits.MaxRejects {
			return sandbox.KitGrantRequest{}, invalid("%d capability types are turned off; the limit is %d", len(*body.RejectCapabilities), kits.MaxRejects).withReason(sandbox.ReasonKitInvalid)
		}
		req.Reject = append([]string(nil), *body.RejectCapabilities...)
	}
	if body.Accept != nil {
		// A list that is set, even an empty one, is a check.
		req.Accept = append([]string{}, *body.Accept...)
	}
	req.Agent = deref(body.Agent)
	return req, nil
}

// DeleteKitGrant implements api.ServerInterface.
func (s *server) DeleteKitGrant(w http.ResponseWriter, r *http.Request, id string) {
	if s.opts.KitGrants == nil {
		s.writeError(w, r, unavailable("the kit grant store is not available"))
		return
	}
	if !validGrantID(id) {
		s.writeError(w, r, invalid("a kit grant ID has %d lowercase hex digits", grantIDLen).
			withHint("List the grants with: sandpit kit grants"))
		return
	}
	if _, err := s.opts.KitGrants.Delete(id); err != nil {
		if errors.Is(err, kits.ErrGrantNotFound) {
			s.writeError(w, r, notFound("no kit grant has the ID %s", id).withHint("List the grants with: sandpit kit grants"))
			return
		}
		s.writeError(w, r, kitGrantStoreError(err))
		return
	}
	s.log.Info("kit grant removed", "id", id)
	w.WriteHeader(http.StatusNoContent)
}

// validGrantID tells if id has the form of a kit grant ID.
func validGrantID(id string) bool {
	if len(id) != grantIDLen {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// kitGrantStoreError maps an error of the grant store. A grant file that
// is not valid gives 409.
func kitGrantStoreError(err error) error {
	if errors.Is(err, kits.ErrGrantFile) {
		return conflict("%s", err.Error()).withHint("Remove the kit grant file, and approve the kits again.")
	}
	return err
}

// apiKitGrant converts a grant. The identity shows the repository and
// the digest of each kit.
func apiKitGrant(g kits.Grant) api.KitGrant {
	return api.KitGrant{
		Id:         g.ID,
		Identity:   g.DisplayIdentity(),
		Surface:    surfaceMap(g.Surface),
		Rejected:   slicePtr(g.Rejected),
		ApprovedAt: g.ApprovedAt,
	}
}

// surfaceMap returns a surface in the JSON form of the Kit Specification.
func surfaceMap(s spec.Surface) map[string]any {
	out := map[string]any{}
	data, err := json.Marshal(s)
	if err != nil {
		return out
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return map[string]any{}
	}
	return out
}

// answerKitApproval answers the approval id when it is a kit approval.
// It returns true when it wrote the answer. AnswerApproval calls it
// after it reads the body. A reject list is valid for a kit approval
// only: for another approval that waits, it gives 400.
func (s *server) answerKitApproval(w http.ResponseWriter, r *http.Request, id string, body api.ApprovalAnswer) bool {
	traceHook("answerKitApproval")
	kind := s.approvalKind(id)
	if kind != approvals.KindKit {
		if kind != "" && body.Reject != nil && len(*body.Reject) > 0 {
			s.writeError(w, r, invalid("only a kit approval takes a reject list"))
			return true
		}
		return false
	}
	a := approvals.KitAnswer{Decision: policy.Action(body.Decision), Scope: approvals.ScopeOnce}
	switch a.Decision {
	case policy.Allow, policy.Deny:
	default:
		s.writeError(w, r, invalid("decision must be allow or deny, not %q", body.Decision))
		return true
	}
	if body.Scope != nil {
		a.Scope = string(*body.Scope)
	}
	switch a.Scope {
	case approvals.ScopeOnce, approvals.ScopeAlways:
	case approvals.ScopeSandbox:
		s.writeError(w, r, invalid("a kit approval takes the scope once or always, not sandbox").
			withHint(`To allow this create only, answer with the scope "once". To store a grant for the kits, answer with the scope "always".`))
		return true
	default:
		s.writeError(w, r, invalid("scope must be once or always, not %q", a.Scope))
		return true
	}
	if a.Decision == policy.Deny && a.Scope != approvals.ScopeOnce {
		s.writeError(w, r, invalid("a deny answers this request only, so its scope must be once, not %q", a.Scope).
			withHint("The next create with these kits asks again."))
		return true
	}
	if body.Reject != nil && len(*body.Reject) > 0 {
		if a.Decision == policy.Deny {
			s.writeError(w, r, invalid("only an allow can turn off optional capabilities"))
			return true
		}
		if len(*body.Reject) > approvals.MaxKitOptional {
			s.writeError(w, r, invalid("the answer turns off %d capability types; the limit is %d", len(*body.Reject), approvals.MaxKitOptional))
			return true
		}
		a.Reject = append([]string(nil), *body.Reject...)
	}
	p, err := s.opts.Approvals.AnswerKit(id, a)
	if err != nil {
		s.writeError(w, r, err)
		return true
	}
	// The log has no widening and no type: they come from the kits.
	s.log.Info("approval answered", "id", id, "kind", p.Kind, "decision", string(a.Decision), "scope", a.Scope, "rejected", len(a.Reject))
	writeJSON(w, http.StatusOK, apiApproval(p))
	return true
}

// fillApprovalKit sets the kit fields of an approval. apiApproval calls
// it. The approvals manager has cleaned the text.
func fillApprovalKit(out *api.Approval, p approvals.Pending) {
	traceHook("fillApprovalKit")
	k := p.Kit
	if k == nil {
		return
	}
	ka := api.KitApproval{
		Identity:    k.Identity,
		DisplayName: ptrIf(k.DisplayName),
		Refs:        slicePtr(k.Refs),
		Widenings:   make([]api.KitWidening, 0, len(k.Widenings)),
	}
	for _, w := range k.Widenings {
		ka.Widenings = append(ka.Widenings, api.KitWidening{Kind: w.Kind, Type: w.Type, Detail: ptrIf(w.Detail), Warning: ptrIf(w.Warning)})
	}
	if len(k.Optional) > 0 {
		opt := make([]api.KitCapability, 0, len(k.Optional))
		for _, c := range k.Optional {
			opt = append(opt, api.KitCapability{
				Type:        c.Type,
				Name:        ptrIf(c.Name),
				Kit:         ptrIf(c.Kit),
				Group:       ptrIf(c.Group),
				Description: ptrIf(c.Description),
				Optional:    ptr(true),
				Claimed:     true,
			})
		}
		ka.Optional = &opt
	}
	ka.RetainedVolumes = apiRetainedVolumes(k.Retained)
	out.Kit = &ka
}

// apiRetainedVolumes converts the kept volumes of a kit approval, or gives
// nil for none.
func apiRetainedVolumes(vols []approvals.KitVolume) *[]api.KitRetainedVolume {
	if len(vols) == 0 {
		return nil
	}
	out := make([]api.KitRetainedVolume, 0, len(vols))
	for _, v := range vols {
		rv := api.KitRetainedVolume{Name: v.Name, Path: v.Path}
		if v.UsedBytes >= 0 {
			rv.UsedBytes = ptr(v.UsedBytes)
		}
		out = append(out, rv)
	}
	return &out
}
