package clienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"weak"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kits of a sandbox.
//
// The fake keeps the kit data of each sandbox in memory, as the daemon
// does, in short:
//
//   - POST /v1/sandboxes with kits: 1 to 32 kits, each with a ref and at
//     most 128 arguments of at most 4096 bytes, and at most 128
//     capability types to turn off (400). A kit reference is checked and
//     normalised as for a kit pull (kitRef). A request with kits and a
//     template, and a request with reject_capabilities or kit_options and
//     no kits, give 400. The fake has no registry and no capability
//     handlers, so it does not compose the kits: the new sandbox gets the
//     kit summary with the normalised references. An empty kit list is
//     the same as no kits.
//   - GET /v1/sandboxes/{id}/kit: the references with each argument value
//     replaced by "[redacted]", a lock that has the same data, an empty
//     surface, and the phase. The phase is runtime while the sandbox
//     runs, and else the phase of the last start. A sandbox with no kits
//     gives 404.
//   - POST /v1/sandboxes/{id}/recreate: a sandbox with no kits gives 409.
//     The request is checked as a create request. The operation of the
//     kind sandbox.recreate ends as the other operations do (OpPolls);
//     then the sandbox has the new kits, and the phase is empty until the
//     next start.
//
// SystemInfo has no kit capability types, because the fake claims none,
// and the Kit Specification version of the daemon.

// kitSpecVersion is the version of the Kit Specification of the daemon
// (kits.SpecVersion).
const kitSpecVersion = "3.0.0-m.14"

// redactedValue replaces each argument value, as in the daemon
// (sandbox.RedactedValue).
const redactedValue = "[redacted]"

// Limits of the kit part of a request, as in the daemon.
const (
	maxSandboxKits    = 32
	maxSandboxRejects = 128
)

// sandboxKitData is the kit data of one sandbox. Use it only with s.mu
// held.
type sandboxKitData struct {
	refs   []api.KitRefArgs
	reject []string
	phase  string
}

// sandboxKitTable holds the kit data of the sandboxes of each fake
// daemon, by sandbox name. The Server type has no field for it, so the
// data is in this table. A cleanup removes the data of a Server that is
// not reachable. Lock order: s.mu, then sandboxKitTable.mu.
var sandboxKitTable = struct {
	mu   sync.Mutex
	data map[weak.Pointer[Server]]map[string]*sandboxKitData
}{data: map[weak.Pointer[Server]]map[string]*sandboxKitData{}}

// sandboxKits returns the kit data of the sandboxes of s, by name. The
// caller holds s.mu.
func (s *Server) sandboxKits() map[string]*sandboxKitData {
	key := weak.Make(s)
	sandboxKitTable.mu.Lock()
	defer sandboxKitTable.mu.Unlock()
	d, ok := sandboxKitTable.data[key]
	if !ok {
		d = map[string]*sandboxKitData{}
		sandboxKitTable.data[key] = d
		runtime.AddCleanup(s, func(k weak.Pointer[Server]) {
			sandboxKitTable.mu.Lock()
			delete(sandboxKitTable.data, k)
			sandboxKitTable.mu.Unlock()
		}, key)
	}
	return d
}

// SandboxKitRejects returns the capability types that the last create or
// recreate of the sandbox name turned off.
func (s *Server) SandboxKitRejects(name string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.sandboxKits()[name]; d != nil {
		return slices.Clone(d.reject)
	}
	return nil
}

// GetSandboxKit implements api.ServerInterface.
func (s *Server) GetSandboxKit(w http.ResponseWriter, _ *http.Request, id api.SandboxID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	d := s.sandboxKits()[sb.Name]
	if sb.Kit == nil || d == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("sandbox %s has no kits", sb.Name), "")
		return
	}
	out := api.SandboxKit{Lock: fakeLock(d.refs), Refs: cloneKitRefArgs(d.refs), Surface: &map[string]any{}}
	phase := d.phase
	if sb.State == api.SandboxStateRunning {
		phase = "runtime"
	}
	if phase != "" {
		out.Phase = ptr(api.KitPhase(phase))
	}
	writeJSON(w, http.StatusOK, out)
}

// RecreateSandbox implements api.ServerInterface.
func (s *Server) RecreateSandbox(w http.ResponseWriter, r *http.Request, id api.SandboxID, _ api.RecreateSandboxParams) {
	var req api.SandboxRecreate
	if !decodeKitBody(w, r, &req) {
		return
	}
	var refs []api.KitRefArgs
	if req.Kits != nil {
		if len(*req.Kits) == 0 {
			writeError(w, http.StatusBadRequest, "invalid_argument", "kits is empty", "Leave kits out to keep the kits of the sandbox.")
			return
		}
		var e *api.Error
		if refs, e = checkSandboxKits(*req.Kits, req.RejectCapabilities); e != nil {
			writeAPIError(w, e)
			return
		}
	} else if req.RejectCapabilities != nil && len(*req.RejectCapabilities) > maxSandboxRejects {
		writeAPIError(w, sandboxKitInvalid("too many capability types to turn off: %d (the limit is %d)", len(*req.RejectCapabilities), maxSandboxRejects))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	kd := s.sandboxKits()
	d := kd[sb.Name]
	if sb.Kit == nil || d == nil {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s has no kits", sb.Name), "Only a sandbox with kits can be made again.")
		return
	}
	var reject []string
	if req.RejectCapabilities != nil {
		reject = slices.Clone(*req.RejectCapabilities)
	}
	name := sb.Name
	noGrant := s.kitGrantError(deref(req.Kits))
	op := s.newOp(api.OperationKindSandboxRecreate, sb.Id, func(op *api.Operation) {
		if noGrant != nil {
			op.State = api.OperationStateFailed
			op.Error = noGrant
			return
		}
		cur := s.Sandboxes[sb.Id]
		data := kd[name]
		if cur == nil || data == nil {
			return
		}
		if refs != nil {
			data.refs = refs
			cur.Kit = &api.SandboxKitSummary{Refs: kitRefNames(refs)}
		}
		if reject != nil {
			data.reject = reject
		}
		data.phase = ""
		if cur.Kit != nil {
			cur.Kit.Phase = nil
		}
		op.Sandbox = opSandbox(cur)
	})
	writeJSON(w, http.StatusAccepted, op)
}

// createKitOptions applies the kits of a create request to sb, the new
// sandbox. CreateSandbox calls it with s.mu held, after it checks the
// request and before it adds the sandbox. A non-nil error stops the
// create.
func (s *Server) createKitOptions(req *api.SandboxCreate, sb *api.Sandbox) *api.Error {
	hasKits := req.Kits != nil && len(*req.Kits) > 0
	if !hasKits {
		if req.RejectCapabilities != nil && len(*req.RejectCapabilities) > 0 || req.KitOptions != nil {
			return &api.Error{Code: "invalid_argument", Message: "reject_capabilities and kit_options need kits", Hint: ptr("Give at least one kit.")}
		}
		return nil
	}
	if req.Template != nil && *req.Template != "" {
		return &api.Error{Code: "invalid_argument", Message: "a sandbox with kits cannot have a template",
			Hint: ptr("Give a template or kits, not both. The image of a sandbox with kits comes from its workload kit.")}
	}
	refs, e := checkSandboxKits(*req.Kits, req.RejectCapabilities)
	if e != nil {
		return e
	}
	var reject []string
	if req.RejectCapabilities != nil {
		reject = slices.Clone(*req.RejectCapabilities)
	}
	s.sandboxKits()[sb.Name] = &sandboxKitData{refs: refs, reject: reject}
	sb.Kit = &api.SandboxKitSummary{Refs: kitRefNames(refs)}
	return nil
}

// checkSandboxKits checks the kits of a create or recreate request, and
// returns them with normalised references and redacted argument values.
// A message gives only the place of a bad argument, never its value.
func checkSandboxKits(list []api.KitRefArgs, reject *[]string) ([]api.KitRefArgs, *api.Error) {
	switch {
	case len(list) > maxSandboxKits:
		return nil, sandboxKitInvalid("too many kits: %d (the limit is %d)", len(list), maxSandboxKits)
	case reject != nil && len(*reject) > maxSandboxRejects:
		return nil, sandboxKitInvalid("too many capability types to turn off: %d (the limit is %d)", len(*reject), maxSandboxRejects)
	}
	out := make([]api.KitRefArgs, 0, len(list))
	seen := map[string]bool{}
	for i, k := range list {
		raw := strings.TrimSpace(k.Ref)
		if raw == "" {
			return nil, sandboxKitInvalid("kits[%d].ref is required", i)
		}
		ref, e := kitRef(raw)
		if e != nil {
			return nil, e
		}
		if seen[ref] {
			e := sandboxKitInvalid("the kit %s is in the list two times", ref)
			e.Reason = ptr(reasonKitInvalid)
			return nil, e
		}
		seen[ref] = true
		ra := api.KitRefArgs{Ref: ref}
		if k.Args != nil {
			if len(*k.Args) > maxKitArgs {
				return nil, sandboxKitInvalid("kits[%d] has %d arguments (the limit is %d)", i, len(*k.Args), maxKitArgs)
			}
			args := make(map[string]string, len(*k.Args))
			for name, v := range *k.Args {
				if len(v) > maxKitArgValue {
					return nil, sandboxKitInvalid("an argument of kits[%d] is longer than %d bytes", i, maxKitArgValue)
				}
				// The fake keeps no value.
				args[name] = redactedValue
			}
			if len(args) > 0 {
				ra.Args = &args
			}
		}
		out = append(out, ra)
	}
	return out, nil
}

// sandboxKitInvalid returns an invalid_argument error.
func sandboxKitInvalid(format string, a ...any) *api.Error {
	return &api.Error{Code: "invalid_argument", Message: fmt.Sprintf(format, a...)}
}

// kitRefNames returns the references of refs.
func kitRefNames(refs []api.KitRefArgs) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.Ref)
	}
	return out
}

// cloneKitRefArgs returns a deep copy of refs.
func cloneKitRefArgs(refs []api.KitRefArgs) []api.KitRefArgs {
	out := make([]api.KitRefArgs, 0, len(refs))
	for _, r := range refs {
		c := api.KitRefArgs{Ref: r.Ref}
		if r.Args != nil {
			args := make(map[string]string, len(*r.Args))
			for k, v := range *r.Args {
				args[k] = v
			}
			c.Args = &args
		}
		out = append(out, c)
	}
	return out
}

// fakeLock returns a lock as JSON text for refs, in the form of the lock
// of the kit library, with the redacted arguments.
func fakeLock(refs []api.KitRefArgs) string {
	type lockedKit struct {
		Reference string            `json:"reference"`
		Args      map[string]string `json:"args,omitempty"`
	}
	lock := struct {
		Version int         `json:"version"`
		Kits    []lockedKit `json:"kits"`
	}{Version: 1, Kits: []lockedKit{}}
	for _, r := range refs {
		k := lockedKit{Reference: r.Ref}
		if r.Args != nil {
			k.Args = map[string]string{}
			names := make([]string, 0, len(*r.Args))
			for n := range *r.Args {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				k.Args[n] = redactedValue
			}
		}
		lock.Kits = append(lock.Kits, k)
	}
	data, _ := json.Marshal(lock)
	return string(data)
}

// fillSystemInfoKits sets the kit fields of the system information.
// GetSystemInfo calls it with s.mu held. The fake claims no capability
// type.
func (s *Server) fillSystemInfoKits(info *api.SystemInfo) {
	info.KitCapabilities = &[]string{}
	info.KitSpecVersion = ptr(kitSpecVersion)
}
