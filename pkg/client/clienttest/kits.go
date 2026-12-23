package clienttest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/itbm/sandpit/internal/templates/imageref"
	"github.com/itbm/sandpit/pkg/api"
)

// The kit library on the host.
//
// The fake keeps the kits in memory. AddKit adds a kit, and Kits returns
// them. The endpoints check a request as the daemon does, in short:
//
//   - POST /v1/kits/pull: ref is required. A folder (a reference that
//     starts with "." or "/") gives 400 with the reason kit_invalid and
//     the hint "Build the kit first with: sandpit kit build REF". A
//     "docker-archive:" reference and a bad registry reference give 400
//     with the reason kit_invalid. "oci-layout:PATH[:TAG]" is accepted,
//     because the fake has no token scopes. The operation of the kind
//     kit.pull ends as the other operations do (OpPolls). When it ends,
//     the fake adds the kit, or sets a new pull time on a kit with the
//     same reference. With SetFailKitPull, the operation fails with that
//     error instead. CancelOperation cancels a pull that has not ended.
//     KitPulls records each pull that the fake accepted.
//   - POST /v1/kits/inspect: 1 to 32 kits, each with a ref, at most 128
//     capability types to turn off, and at most 128 arguments of at most
//     4096 bytes for each kit (400). A kit that is not in the fake gives
//     404, because the fake has no registry. With SetKitInspection, the
//     answer is that inspection. Otherwise the answer has the kits, one
//     capability for each capability type of a kit, no widenings and an
//     empty surface. Each type is unsupported, as in a daemon that claims
//     no capability type, except a type that reject_capabilities names.
//   - DELETE /v1/kits/{id}: id is a kit ID, a digest or a reference. An
//     unknown kit gives 404. A kit is in use, and gives 409, when its
//     in_use is true, when the template digest of a sandbox is the kit
//     digest, or when the kit references of a sandbox have its reference.
//
// Kit references are normalised as in the daemon, for example "acme/kit:1"
// becomes "docker.io/acme/kit:1".

// Limits of a kit inspection, as in the daemon.
const (
	maxInspectKits    = 32
	maxInspectRejects = 128
	maxKitArgs        = 128
	maxKitArgValue    = 4096
)

// reasonKitInvalid is the reason of an error for a kit that is not valid.
const reasonKitInvalid = "kit_invalid"

// kitData is the kit data of one fake daemon. Use it only with s.mu held.
type kitData struct {
	kits       []api.Kit
	pulls      []string
	failPull   *api.Error
	inspection *api.KitInspection
}

// kitTable holds the kit data of each fake daemon. The Server type has no
// field for it, so the data is in this table. A cleanup removes the data
// of a Server that is not reachable. Lock order: s.mu, then kitTable.mu.
var kitTable = struct {
	mu   sync.Mutex
	data map[weak.Pointer[Server]]*kitData
}{data: map[weak.Pointer[Server]]*kitData{}}

// kitsOf returns the kit data of s. The caller holds s.mu.
func (s *Server) kitsOf() *kitData {
	key := weak.Make(s)
	kitTable.mu.Lock()
	defer kitTable.mu.Unlock()
	d, ok := kitTable.data[key]
	if !ok {
		d = &kitData{}
		kitTable.data[key] = d
		runtime.AddCleanup(s, func(k weak.Pointer[Server]) {
			kitTable.mu.Lock()
			delete(kitTable.data, k)
			kitTable.mu.Unlock()
		}, key)
	}
	return d
}

// AddKit adds a kit to the fake and returns it as the fake keeps it. The
// fake sets the fields that k does not set: digest (from the reference),
// id (from the digest), kind (workload), capabilities (none) and
// pulled_at (now). A kit with the same digest is replaced. Do not call it
// under Lock.
func (s *Server) AddKit(k api.Kit) api.Kit {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.kitsOf()
	k = fillKit(k)
	if i := slices.IndexFunc(d.kits, func(x api.Kit) bool { return x.Digest == k.Digest }); i >= 0 {
		d.kits[i] = k
	} else {
		d.kits = append(d.kits, k)
	}
	return cloneKit(k)
}

// Kits returns the kits of the fake, as they are kept: in_use is the value
// of AddKit, not the value that GET /v1/kits shows. Do not call it under
// Lock.
func (s *Server) Kits() []api.Kit {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.kitsOf()
	out := make([]api.Kit, 0, len(d.kits))
	for _, k := range d.kits {
		out = append(out, cloneKit(k))
	}
	return out
}

// KitPulls returns the references of the kit pulls that the fake
// accepted, as the requests gave them. Do not call it under Lock.
func (s *Server) KitPulls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.kitsOf().pulls)
}

// SetFailKitPull makes the kit pull operations that start after the call
// fail with e at their end. nil turns it off. Do not call it under Lock.
func (s *Server) SetFailKitPull(e *api.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kitsOf().failPull = e
}

// SetKitInspection sets the answer of POST /v1/kits/inspect for a request
// that has good values. nil makes the fake build the answer from its
// kits. Do not call it under Lock.
func (s *Server) SetKitInspection(ins *api.KitInspection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ins == nil {
		s.kitsOf().inspection = nil
		return
	}
	c := cloneInspection(*ins)
	s.kitsOf().inspection = &c
}

// ListKits implements api.ServerInterface.
func (s *Server) ListKits(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.kitsOf()
	out := api.KitList{Items: make([]api.Kit, 0, len(d.kits))}
	for _, k := range d.kits {
		out.Items = append(out.Items, s.shownKit(k))
	}
	writeJSON(w, http.StatusOK, out)
}

// PullKit implements api.ServerInterface.
func (s *Server) PullKit(w http.ResponseWriter, r *http.Request, _ api.PullKitParams) {
	var req api.KitPull
	if !decodeKitBody(w, r, &req) {
		return
	}
	raw := strings.TrimSpace(req.Ref)
	if raw == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "ref is required", `For example {"ref": "docker.io/acme/kit:1"}.`)
		return
	}
	ref, e := kitRef(raw)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.kitsOf()
	d.pulls = append(d.pulls, req.Ref)
	fail := d.failPull
	op := s.newOp(api.OperationKindKitPull, ref, func(op *api.Operation) {
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			return
		}
		now := time.Now().UTC()
		if i := slices.IndexFunc(d.kits, func(k api.Kit) bool { return k.Ref == ref }); i >= 0 {
			d.kits[i].PulledAt = now
			return
		}
		d.kits = append(d.kits, fillKit(api.Kit{Ref: ref, PulledAt: now, SizeBytes: 1 << 20}))
	})
	writeJSON(w, http.StatusAccepted, op)
}

// InspectKit implements api.ServerInterface.
func (s *Server) InspectKit(w http.ResponseWriter, r *http.Request, _ api.InspectKitParams) {
	var req api.KitInspectRequest
	if !decodeKitBody(w, r, &req) {
		return
	}
	if e := checkInspect(req); e != nil {
		writeAPIError(w, e)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.kitsOf()
	if d.inspection != nil {
		writeJSON(w, http.StatusOK, cloneInspection(*d.inspection))
		return
	}
	reject := map[string]bool{}
	if req.RejectCapabilities != nil {
		for _, t := range *req.RejectCapabilities {
			reject[t] = true
		}
	}
	out := api.KitInspection{
		Kits:         []api.Kit{},
		Capabilities: []api.KitCapability{},
		Widenings:    []api.KitWidening{},
		Surface:      map[string]any{},
	}
	unsupported := map[string]bool{}
	for _, ka := range req.Kits {
		k := d.find(ka.Ref)
		if k == nil {
			writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("the kit %q is not on the host", ka.Ref),
				"Pull the kit first: sandpit kit pull "+ka.Ref)
			return
		}
		out.Kits = append(out.Kits, s.shownKit(*k))
		for _, t := range k.Capabilities {
			out.Capabilities = append(out.Capabilities, api.KitCapability{Type: t, Claimed: false, Kit: ptr(k.Ref), Optional: ptr(false)})
			if !reject[t] {
				unsupported[t] = true
			}
		}
	}
	if len(unsupported) > 0 {
		list := make([]string, 0, len(unsupported))
		for t := range unsupported {
			list = append(list, t)
		}
		sort.Strings(list)
		out.Unsupported = &list
	}
	writeJSON(w, http.StatusOK, out)
}

// RemoveKit implements api.ServerInterface.
func (s *Server) RemoveKit(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.kitsOf()
	k := d.find(id)
	if k == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("no kit %q", id), "List the kits with: sandpit kit ls")
		return
	}
	if users, inUse := s.kitUsers(*k); inUse {
		hint := "Remove the sandboxes that use it first."
		if len(users) > 0 {
			hint = "Remove the sandboxes that use it first: sandpit rm " + strings.Join(users, " ")
		}
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("the kit %q is in use", id), hint)
		return
	}
	digest := k.Digest
	d.kits = slices.DeleteFunc(d.kits, func(x api.Kit) bool { return x.Digest == digest })
	w.WriteHeader(http.StatusNoContent)
}

// find returns the kit with this ID, digest or reference, or nil. A
// reference can be in a short form, for example "acme/kit:1".
func (d *kitData) find(key string) *api.Kit {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	norm := key
	if n, err := imageref.Normalise(key); err == nil {
		norm = n
	}
	for i := range d.kits {
		k := &d.kits[i]
		if k.Id == key || k.Digest == key || k.Ref == key || k.Ref == norm {
			return k
		}
		if k.Refs != nil && (slices.Contains(*k.Refs, key) || slices.Contains(*k.Refs, norm)) {
			return k
		}
	}
	return nil
}

// kitUsers returns the sorted names of the sandboxes that use k, and true
// when k is in use. The caller holds s.mu.
func (s *Server) kitUsers(k api.Kit) ([]string, bool) {
	var names []string
	for _, sb := range s.Sandboxes {
		used := sb.Template.Digest != nil && *sb.Template.Digest == k.Digest
		if sb.Kit != nil && slices.Contains(sb.Kit.Refs, k.Ref) {
			used = true
		}
		if used {
			names = append(names, sb.Name)
		}
	}
	sort.Strings(names)
	return names, len(names) > 0 || (k.InUse != nil && *k.InUse)
}

// shownKit returns k as GET /v1/kits shows it. The caller holds s.mu.
func (s *Server) shownKit(k api.Kit) api.Kit {
	out := cloneKit(k)
	_, inUse := s.kitUsers(k)
	out.InUse = ptr(inUse)
	return out
}

// kitRef checks a kit reference of a pull as the daemon does. It returns
// the normalised reference, or the error of the daemon.
func kitRef(raw string) (string, *api.Error) {
	invalid := func(msg, hint string) *api.Error {
		e := &api.Error{Code: "invalid_argument", Message: msg, Reason: ptr(reasonKitInvalid)}
		if hint != "" {
			e.Hint = &hint
		}
		return e
	}
	switch {
	case strings.HasPrefix(raw, "oci-layout:"):
		if !strings.HasPrefix(strings.TrimPrefix(raw, "oci-layout:"), "/") {
			return "", invalid(fmt.Sprintf("the kit reference %q must give an absolute path after oci-layout:", raw), "")
		}
		return raw, nil
	case strings.HasPrefix(raw, "docker-archive:"):
		return "", invalid(fmt.Sprintf("the kit reference %q names a Docker image archive; use a registry reference or oci-layout:PATH", raw), "")
	case strings.HasPrefix(raw, ".") || strings.HasPrefix(raw, "/"):
		return "", invalid(fmt.Sprintf("the kit %q is a folder", raw), "Build the kit first with: sandpit kit build "+raw)
	}
	n, err := imageref.Normalise(raw)
	if err != nil {
		return "", invalid(fmt.Sprintf("the kit reference %q is not valid", raw), "")
	}
	return n, nil
}

// checkInspect checks the limits of an inspection, as the daemon does.
func checkInspect(req api.KitInspectRequest) *api.Error {
	bad := func(format string, a ...any) *api.Error {
		return &api.Error{Code: "invalid_argument", Message: fmt.Sprintf(format, a...)}
	}
	switch {
	case len(req.Kits) == 0:
		e := bad("kits is required")
		e.Hint = ptr(`For example {"kits": [{"ref": "docker.io/acme/kit:1"}]}.`)
		return e
	case len(req.Kits) > maxInspectKits:
		return bad("too many kits: %d (the limit is %d)", len(req.Kits), maxInspectKits)
	case req.RejectCapabilities != nil && len(*req.RejectCapabilities) > maxInspectRejects:
		return bad("too many capability types to turn off: %d (the limit is %d)", len(*req.RejectCapabilities), maxInspectRejects)
	}
	for i, k := range req.Kits {
		if strings.TrimSpace(k.Ref) == "" {
			return bad("kits[%d].ref is required", i)
		}
		if k.Args == nil {
			continue
		}
		if len(*k.Args) > maxKitArgs {
			return bad("kits[%d] has %d arguments (the limit is %d)", i, len(*k.Args), maxKitArgs)
		}
		for _, v := range *k.Args {
			// The value can be private: the message gives only the place.
			if len(v) > maxKitArgValue {
				return bad("an argument of kits[%d] is longer than %d bytes", i, maxKitArgValue)
			}
		}
	}
	return nil
}

// decodeKitBody decodes a JSON body of at most 1 MiB with no unknown
// fields, as the daemon does. It writes the error and returns false for a
// bad body.
func decodeKitBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the request body is not valid JSON", "")
		return false
	}
	return true
}

// fillKit sets the fields of a new kit that k does not set.
func fillKit(k api.Kit) api.Kit {
	if k.Digest == "" {
		if _, d, ok := strings.Cut(k.Ref, "@"); ok {
			k.Digest = d
		} else {
			sum := sha256.Sum256([]byte("kit\x00" + k.Ref))
			k.Digest = "sha256:" + hex.EncodeToString(sum[:])
		}
	}
	if k.Id == "" {
		id := strings.TrimPrefix(k.Digest, "sha256:")
		k.Id = id[:min(len(id), 12)]
	}
	if k.Kind == "" {
		k.Kind = api.KitKindWorkload
	}
	if k.Capabilities == nil {
		k.Capabilities = []string{}
	}
	if k.PulledAt.IsZero() {
		k.PulledAt = time.Now().UTC()
	}
	return cloneKit(k)
}

// cloneKit copies the slices and pointers of k.
func cloneKit(k api.Kit) api.Kit {
	k.Capabilities = slices.Clone(k.Capabilities)
	k.Licenses = cloneStrings(k.Licenses)
	k.Refs = cloneStrings(k.Refs)
	if k.InUse != nil {
		k.InUse = ptr(*k.InUse)
	}
	return k
}

// cloneInspection copies the kits and slices of an inspection. The
// surface is copied through JSON.
func cloneInspection(ins api.KitInspection) api.KitInspection {
	out := ins
	out.Kits = make([]api.Kit, 0, len(ins.Kits))
	for _, k := range ins.Kits {
		out.Kits = append(out.Kits, cloneKit(k))
	}
	out.Capabilities = slices.Clone(ins.Capabilities)
	out.Widenings = slices.Clone(ins.Widenings)
	out.Unsupported = cloneStrings(ins.Unsupported)
	out.Warnings = cloneStrings(ins.Warnings)
	out.Surface = nil
	if b, err := json.Marshal(ins.Surface); err == nil {
		_ = json.Unmarshal(b, &out.Surface)
	}
	if out.Surface == nil {
		out.Surface = map[string]any{}
	}
	if out.Capabilities == nil {
		out.Capabilities = []api.KitCapability{}
	}
	if out.Widenings == nil {
		out.Widenings = []api.KitWidening{}
	}
	return out
}

// cloneStrings copies an optional list of strings.
func cloneStrings(p *[]string) *[]string {
	if p == nil {
		return nil
	}
	c := slices.Clone(*p)
	return &c
}
