package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kits of a sandbox.
//
//   - GET /v1/sandboxes/{id}/kit gives the kit state of a sandbox with
//     kits: the references, the lock, the selection records, the surface
//     and the phase. The manager replaces each argument value with
//     sandbox.RedactedValue first, so that no value goes to a client.
//   - POST /v1/sandboxes/{id}/recreate starts an operation of the kind
//     sandbox.recreate.
//   - A create request with kits gives them to the manager
//     (createKitOptions).
//
// A host path in kit_options, and an oci-layout kit reference, need the
// admin scope (authorizeKitRequest).

// sandboxKitManager is the part of the sandbox manager that the kit
// endpoints of a sandbox use. *sandbox.Manager implements it. A manager
// without it gives 501.
type sandboxKitManager interface {
	KitState(key string) (*kits.KitState, error)
	Recreate(ctx context.Context, key string, req sandbox.RecreateRequest) (*sandbox.Operation, error)
}

var _ sandboxKitManager = (*sandbox.Manager)(nil)

// retainedVolumeManager is the part of the sandbox manager that lists the
// kept volumes of an earlier sandbox that a kit sandbox got again.
// *sandbox.Manager implements it. GET /v1/sandboxes/{id}/kit leaves the
// list out for a manager without it.
type retainedVolumeManager interface {
	RetainedVolumes(key string) ([]sandbox.RetainedVolume, error)
}

var _ retainedVolumeManager = (*sandbox.Manager)(nil)

// maxKitRejects limits the capability types to turn off, as in the API
// description.
const maxKitRejects = 128

// sandboxKitManager returns the manager of the kit endpoints of a
// sandbox, or writes an error.
func (s *server) sandboxKitManager(w http.ResponseWriter, r *http.Request) (sandboxKitManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	km, ok := m.(sandboxKitManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
			"this daemon has no kit store"))
		return nil, false
	}
	return km, true
}

// GetSandboxKit implements api.ServerInterface.
func (s *server) GetSandboxKit(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.sandboxKitManager(w, r)
	if !ok {
		return
	}
	st, err := m.KitState(id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := apiSandboxKit(st)
	if rm, ok := m.(retainedVolumeManager); ok {
		vols, err := rm.RetainedVolumes(id)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		out.RetainedVolumes = apiSandboxRetained(vols)
	}
	writeJSON(w, http.StatusOK, out)
}

// apiSandboxRetained converts the kept volumes that a kit sandbox got
// again, or gives nil for none.
func apiSandboxRetained(vols []sandbox.RetainedVolume) *[]api.KitRetainedVolume {
	if len(vols) == 0 {
		return nil
	}
	kv := make([]approvals.KitVolume, 0, len(vols))
	for _, v := range vols {
		kv = append(kv, approvals.KitVolume{Name: v.Name, Path: v.Path, UsedBytes: v.UsedBytes})
	}
	return apiRetainedVolumes(kv)
}

// RecreateSandbox implements api.ServerInterface.
func (s *server) RecreateSandbox(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.RecreateSandboxParams) {
	m, ok := s.sandboxKitManager(w, r)
	if !ok {
		return
	}
	var body api.SandboxRecreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	var req sandbox.RecreateRequest
	if body.Kits != nil {
		if len(*body.Kits) == 0 {
			s.writeError(w, r, invalid("kits is empty").withHint("Leave kits out to keep the kits of the sandbox."))
			return
		}
		refs, e := kitRefArgs(*body.Kits)
		if e != nil {
			s.writeError(w, r, e)
			return
		}
		req.Kits = refs
	}
	if body.RejectCapabilities != nil {
		if len(*body.RejectCapabilities) > maxKitRejects {
			s.writeError(w, r, invalid("too many capability types to turn off: %d (the limit is %d)", len(*body.RejectCapabilities), maxKitRejects))
			return
		}
		// Not nil, also when empty: an empty list turns the types on
		// again.
		req.RejectCapabilities = append([]string{}, *body.RejectCapabilities...)
	}
	req.KitOptions = sandboxKitOptions(body.KitOptions)
	if e := authorizeKitRequest(r, req.Kits, body.KitOptions); e != nil {
		s.writeError(w, r, e)
		return
	}
	op, err := m.Recreate(withTerminal(background(r), params.SandpitTerminal), id, req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// createKitOptions adds the kits of a create request to req.
// CreateSandbox calls it after the scope check of the token
// (authorizeCreate). It checks the scope of the kit fields again, so that
// a change of authorizeCreate cannot let a host path through. An empty kit
// list is the same as no kits.
func (s *server) createKitOptions(r *http.Request, body *api.SandboxCreate, req *sandbox.CreateRequest) *apiError {
	traceHook("createKitOptions")
	if body.Kits != nil && len(*body.Kits) > 0 {
		refs, e := kitRefArgs(*body.Kits)
		if e != nil {
			return e
		}
		req.Kits = refs
	}
	if body.RejectCapabilities != nil && len(*body.RejectCapabilities) > 0 {
		if len(*body.RejectCapabilities) > maxKitRejects {
			return invalid("too many capability types to turn off: %d (the limit is %d)", len(*body.RejectCapabilities), maxKitRejects)
		}
		req.RejectCapabilities = slices.Clone(*body.RejectCapabilities)
	}
	req.KitOptions = sandboxKitOptions(body.KitOptions)
	return authorizeKitRequest(r, req.Kits, body.KitOptions)
}

// kitRefArgs converts the kit references of a request. It checks the
// limits of the API. A message gives only the place of a bad argument,
// never its value.
func kitRefArgs(list []api.KitRefArgs) ([]kits.RefArgs, *apiError) {
	example := `For example {"kits": [{"ref": "docker.io/acme/kit:1"}]}.`
	if len(list) > kits.MaxKits {
		return nil, invalid("too many kits: %d (the limit is %d)", len(list), kits.MaxKits)
	}
	out := make([]kits.RefArgs, 0, len(list))
	for i, k := range list {
		if strings.TrimSpace(k.Ref) == "" {
			return nil, invalid("kits[%d].ref is required", i).withHint(example)
		}
		ra := kits.RefArgs{Ref: k.Ref}
		if k.Args != nil {
			if len(*k.Args) > maxKitArgs {
				return nil, invalid("kits[%d] has %d arguments (the limit is %d)", i, len(*k.Args), maxKitArgs)
			}
			ra.Args = make(map[string]string, len(*k.Args))
			for name, v := range *k.Args {
				if len(v) > maxKitArgValue {
					return nil, invalid("an argument of kits[%d] is longer than %d bytes", i, maxKitArgValue)
				}
				ra.Args[name] = v
			}
		}
		out = append(out, ra)
	}
	return out, nil
}

// authorizeKitRequest gives 403 insufficient_scope when the principal of r
// is below admin and the request has an oci-layout kit reference or a host
// path in kit_options.
func authorizeKitRequest(r *http.Request, refs []kits.RefArgs, o *api.KitOptions) *apiError {
	for _, k := range refs {
		if e := needAdminForLayout(r, k.Ref); e != nil {
			return e
		}
	}
	if o == nil {
		return nil
	}
	have := tokens.Scope(scopeOf(r))
	if have.Allows(tokens.ScopeAdmin) {
		return nil
	}
	for _, f := range adminKitOptions {
		v := f.get(o)
		if v == nil || *v == "" || f.off != "" && *v == f.off {
			continue
		}
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("kit_options." + f.name + " is a host path. Leave it out, or use a token with the admin scope.")
	}
	return nil
}

// sandboxKitOptions converts the kit options of a request, or gives nil.
func sandboxKitOptions(o *api.KitOptions) *sandbox.KitOptions {
	if o == nil {
		return nil
	}
	out := &sandbox.KitOptions{
		SSHAgentSocket:    deref(o.SshAgentSocket),
		SSHKnownHosts:     deref(o.SshKnownHosts),
		GitIdentityConfig: deref(o.GitIdentityConfig),
		DockerAuthConfig:  deref(o.DockerAuthConfig),
		SkillsHostStore:   deref(o.SkillsHostStore),
		OpenURLIsolated:   deref(o.OpenUrlIsolated),
		OpenURLBudget:     deref(o.OpenUrlBudget),
	}
	if o.SkillsHostMode != nil {
		out.SkillsHostMode = string(*o.SkillsHostMode)
	}
	if o.ClipboardIsolated != nil {
		v := *o.ClipboardIsolated
		out.ClipboardIsolated = &v
	}
	return out
}

// apiSandboxKit converts a kit state that the manager redacted. Each
// selection record gets the field "kit" with the reference of its kit,
// and the field "types" with the capability types of its members.
// The records come from the kits: a client shows them only as escaped
// text.
func apiSandboxKit(st *kits.KitState) api.SandboxKit {
	out := api.SandboxKit{Lock: string(st.LockJSON), Refs: make([]api.KitRefArgs, 0, len(st.Refs))}
	for _, r := range st.Refs {
		ra := api.KitRefArgs{Ref: r.Ref}
		if len(r.Args) > 0 {
			args := make(map[string]string, len(r.Args))
			for k, v := range r.Args {
				args[k] = v
			}
			ra.Args = &args
		}
		out.Refs = append(out.Refs, ra)
	}
	if st.Phase != "" {
		p := api.KitPhase(st.Phase)
		out.Phase = &p
	}
	var selected, skipped []map[string]any
	for _, sel := range st.Selections {
		add := func(list *[]map[string]any, records []spec.SelectionRecord) {
			for _, rec := range records {
				m := jsonObject(rec)
				if m == nil {
					continue
				}
				m["kit"] = sel.Reference
				if types := sel.MemberTypes(rec); len(types) > 0 {
					m["types"] = types
				}
				*list = append(*list, m)
			}
		}
		add(&selected, sel.Selected)
		add(&skipped, sel.Skipped)
	}
	if selected != nil || skipped != nil {
		out.Selection = &api.KitSelection{}
		if selected != nil {
			out.Selection.Selected = &selected
		}
		if skipped != nil {
			out.Selection.Skipped = &skipped
		}
	}
	if m := jsonObject(st.Surface); m != nil {
		out.Surface = &m
	}
	return out
}

// jsonObject returns the JSON form of v as a map, or nil.
func jsonObject(v any) map[string]any {
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

// fillSandboxKit sets the kit summary of a sandbox. apiSandbox calls it.
// The summary has the references with no arguments, and the phase.
func fillSandboxKit(out *api.Sandbox, sb *sandbox.Sandbox) {
	traceHook("fillSandboxKit")
	if sb.Kit == nil {
		return
	}
	k := &api.SandboxKitSummary{Refs: slices.Clone(sb.Kit.Refs)}
	if k.Refs == nil {
		k.Refs = []string{}
	}
	if sb.Kit.Phase != "" {
		p := api.KitPhase(sb.Kit.Phase)
		k.Phase = &p
	}
	if sb.Kit.OnAgent() {
		k.AgentBase, k.AgentTemplate = ptr(true), ptrIf(sb.Kit.Base.Ref)
	}
	out.Kit = k
}

// fillSystemInfoKits sets the kit fields of the system information
// (GetSystemInfo calls it): the capability types that a handler claims,
// and the version of the Kit Specification.
func (s *server) fillSystemInfoKits(info *api.SystemInfo) {
	traceHook("fillSystemInfoKits")
	claimed := kits.Claimed()
	if claimed == nil {
		claimed = []string{}
	}
	info.KitCapabilities = &claimed
	v := kits.SpecVersion
	info.KitSpecVersion = &v
}
