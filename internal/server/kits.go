package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kit library: list, pull, inspect and remove kits. The template store
// of the manager keeps the kits.
//
// Scopes: listKits and inspectKit need read, pullKit and removeKit need
// run. A kit in an OCI layout on the host ("oci-layout:PATH") needs admin
// in pullKit and inspectKit, because it names a path on the daemon host.
// An inspection with the scope read uses only the kits on the host. With
// run or admin, the daemon reads a kit that is not on the host from its
// registry, and stores nothing.

// kitManager is the part of the sandbox manager that the kit endpoints
// use. *sandbox.Manager implements it. A manager without it gives 501.
type kitManager interface {
	Kits() []sandbox.KitInfo
	PullKit(ctx context.Context, ref string) (*sandbox.Operation, error)
	InspectKit(ctx context.Context, req sandbox.KitInspectRequest) (*sandbox.KitInspection, error)
	RemoveKit(key string) error
}

var _ kitManager = (*sandbox.Manager)(nil)

// Limits of a kit inspection, as in the API description.
const (
	maxInspectRejects = 128
	maxKitArgs        = 128
	maxKitArgValue    = 4096
)

// reasonInsufficientScope is the reason of a 403 for a scope that is too
// low.
const reasonInsufficientScope = "insufficient_scope"

// kitManager returns the manager of the kit endpoints, or writes an error.
func (s *server) kitManager(w http.ResponseWriter, r *http.Request) (kitManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	km, ok := m.(kitManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
			"this daemon has no kit store"))
		return nil, false
	}
	return km, true
}

// needAdminForLayout gives 403 insufficient_scope when ref is an OCI
// layout on the host and the principal of r does not have the admin
// scope. It gives nil for every other reference: the manager checks it.
func needAdminForLayout(r *http.Request, ref string) *apiError {
	kr, err := kits.ParseRef(ref)
	if err != nil || kr.Kind != kits.RefLayout {
		return nil
	}
	scope := scopeOf(r)
	if scope == string(api.TokenScopeAdmin) {
		return nil
	}
	return forbidden("this request needs the admin scope; the token has the %s scope", scope).
		withReason(reasonInsufficientScope).
		withHint("A token with the scope run or read can use only registry references. Push the kit to a registry, or use a token with the admin scope.")
}

// ListKits implements api.ServerInterface.
func (s *server) ListKits(w http.ResponseWriter, r *http.Request) {
	m, ok := s.kitManager(w, r)
	if !ok {
		return
	}
	list := m.Kits()
	out := api.KitList{Items: make([]api.Kit, 0, len(list))}
	for _, k := range list {
		out.Items = append(out.Items, apiKit(k))
	}
	writeJSON(w, http.StatusOK, out)
}

// PullKit implements api.ServerInterface. It starts an operation of the
// kind kit.pull.
func (s *server) PullKit(w http.ResponseWriter, r *http.Request, _ api.PullKitParams) {
	m, ok := s.kitManager(w, r)
	if !ok {
		return
	}
	var body api.KitPull
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	ref := strings.TrimSpace(body.Ref)
	if ref == "" {
		s.writeError(w, r, invalid("ref is required").withHint(`For example {"ref": "docker.io/acme/kit:1"}.`))
		return
	}
	if e := needAdminForLayout(r, ref); e != nil {
		s.writeError(w, r, e)
		return
	}
	op, err := m.PullKit(background(r), ref)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// InspectKit implements api.ServerInterface. It composes the kits and
// compares their surface with the stored grant. It stores nothing.
func (s *server) InspectKit(w http.ResponseWriter, r *http.Request, _ api.InspectKitParams) {
	m, ok := s.kitManager(w, r)
	if !ok {
		return
	}
	var body api.KitInspectRequest
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	req, e := inspectRequest(body)
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	for _, k := range req.Kits {
		if e := needAdminForLayout(r, k.Ref); e != nil {
			s.writeError(w, r, e)
			return
		}
	}
	scope := scopeOf(r)
	req.Remote = scope == string(api.TokenScopeRun) || scope == string(api.TokenScopeAdmin)
	ins, err := m.InspectKit(r.Context(), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out, err := apiInspection(ins)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// inspectRequest checks the limits of the API description and converts
// the body. The manager checks the references, the argument names and
// the capability types.
func inspectRequest(body api.KitInspectRequest) (sandbox.KitInspectRequest, *apiError) {
	var req sandbox.KitInspectRequest
	example := `For example {"kits": [{"ref": "docker.io/acme/kit:1"}]}.`
	switch {
	case len(body.Kits) == 0:
		return req, invalid("kits is required").withHint(example)
	case len(body.Kits) > kits.MaxKits:
		return req, invalid("too many kits: %d (the limit is %d)", len(body.Kits), kits.MaxKits)
	case body.RejectCapabilities != nil && len(*body.RejectCapabilities) > maxInspectRejects:
		return req, invalid("too many capability types to turn off: %d (the limit is %d)", len(*body.RejectCapabilities), maxInspectRejects)
	}
	for i, k := range body.Kits {
		if strings.TrimSpace(k.Ref) == "" {
			return req, invalid("kits[%d].ref is required", i).withHint(example)
		}
		ra := kits.RefArgs{Ref: k.Ref}
		if k.Args != nil {
			if len(*k.Args) > maxKitArgs {
				return req, invalid("kits[%d] has %d arguments (the limit is %d)", i, len(*k.Args), maxKitArgs)
			}
			ra.Args = make(map[string]string, len(*k.Args))
			for name, v := range *k.Args {
				// The value can be private: the message gives only the
				// place.
				if len(v) > maxKitArgValue {
					return req, invalid("an argument of kits[%d] is longer than %d bytes", i, maxKitArgValue)
				}
				ra.Args[name] = v
			}
		}
		req.Kits = append(req.Kits, ra)
	}
	if body.RejectCapabilities != nil {
		req.RejectCapabilities = slices.Clone(*body.RejectCapabilities)
	}
	req.Agent = deref(body.Agent)
	return req, nil
}

// RemoveKit implements api.ServerInterface.
func (s *server) RemoveKit(w http.ResponseWriter, r *http.Request, id string) {
	m, ok := s.kitManager(w, r)
	if !ok {
		return
	}
	if err := m.RemoveKit(id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiKit converts a kit of the manager. The text comes from the kit
// descriptor; the template store cleaned it.
func apiKit(k sandbox.KitInfo) api.Kit {
	t := k.Template
	out := api.Kit{
		Id:           t.ID,
		Ref:          t.Ref,
		Digest:       t.KitDigest(),
		PulledAt:     t.PulledAt,
		Capabilities: []string{},
		InUse:        ptr(k.InUse),
		SignedBy:     slicePtr(t.SignedBy),
	}
	if len(t.Refs) > 0 {
		out.Refs = ptr(slices.Clone(t.Refs))
	}
	if info := t.Kit; info != nil {
		out.Kind = api.KitKind(info.Kind)
		out.SizeBytes = info.LayerBytes
		if len(info.Capabilities) > 0 {
			out.Capabilities = slices.Clone(info.Capabilities)
		}
		out.DisplayName = ptrIf(info.DisplayName)
		out.Version = ptrIf(info.Version)
		out.Description = ptrIf(info.Description)
		out.Author = ptrIf(info.Author)
		out.SourceUrl = ptrIf(info.SourceURL)
		if len(info.Licenses) > 0 {
			out.Licenses = ptr(slices.Clone(info.Licenses))
		}
	}
	return out
}

// apiInspection converts an inspection of the manager.
func apiInspection(ins *sandbox.KitInspection) (api.KitInspection, error) {
	out := api.KitInspection{
		Kits:         make([]api.Kit, 0, len(ins.Kits)),
		Capabilities: make([]api.KitCapability, 0, len(ins.Capabilities)),
		Widenings:    make([]api.KitWidening, 0, len(ins.Widenings)),
	}
	for _, k := range ins.Kits {
		out.Kits = append(out.Kits, apiKit(k))
	}
	// An inspection with unsupported types has no decision.
	hasDecision := len(ins.Unsupported) == 0
	for _, c := range ins.Capabilities {
		ac := api.KitCapability{
			Type:        c.Type,
			Claimed:     c.Claimed,
			Name:        ptrIf(c.Name),
			Kit:         ptrIf(c.Kit),
			Group:       ptrIf(c.Group),
			Description: ptrIf(c.Description),
			Optional:    ptr(c.Optional),
		}
		if hasDecision {
			ac.Decision = &api.KitCapabilityDecision{Accepted: c.Selected, Message: ptrIf(c.Message)}
		}
		out.Capabilities = append(out.Capabilities, ac)
	}
	for _, wd := range ins.Widenings {
		out.Widenings = append(out.Widenings, api.KitWidening{
			Kind:    wd.Kind,
			Type:    wd.Type,
			Detail:  ptrIf(wd.Detail),
			Warning: ptrIf(wd.Warning),
		})
	}
	// The surface has the form of the Kit Specification: its JSON form.
	b, err := json.Marshal(ins.Surface)
	if err != nil {
		return out, fmt.Errorf("the surface of the kits: %w", err)
	}
	if err := json.Unmarshal(b, &out.Surface); err != nil {
		return out, fmt.Errorf("the surface of the kits: %w", err)
	}
	if out.Surface == nil {
		out.Surface = map[string]any{}
	}
	out.Unsupported = slicePtr(ins.Unsupported)
	out.Warnings = slicePtr(ins.Warnings)
	return out, nil
}
