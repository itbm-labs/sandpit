package clienttest

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kit grants and the kit approvals. The fake keeps the grants in
// memory, and it does not compose kits. These are its rules:
//
//   - PUT /v1/kits/grants stores a grant with an empty surface. The grant
//     ID comes from the kit identities, so a new tag of the same
//     repository replaces the grant. The identity shows each repository
//     with a digest that the fake makes from the reference.
//   - When the request has an accept list, the fake checks it against
//     the capability types of SetKitCapabilities, less the rejected
//     types. A type that is not in the list gives 409 conflict, and the
//     fake stores no grant.
//   - A kit approval takes the scopes once and always. An allow with
//     the scope always stores a grant for the kits of the approval. A
//     reject list must name optional types of the approval. A reject
//     list on another kind of approval gives 400.
//
// The fake checks the same limits as the daemon: 32 kits, 128 rejected
// types and 128 accepted types.

const (
	fakeMaxKits       = 32
	fakeMaxRejects    = 128
	fakeMaxKitReject  = 128
	fakeGrantIDLen    = 12
	fakeKitNamespace  = "com.docker.sandbox/"
	fakeReasonInvalid = "kit_invalid"
	fakeGrantsHint    = "List the grants with: sandpit kit grants"
)

// kitGrantState is the kit grant data of one fake daemon. s.mu guards
// it.
type kitGrantState struct {
	// grants by ID.
	grants map[string]api.KitGrant
	// agents holds the agent of the grants that a client stored, by ID.
	agents map[string]string
	// caps holds the capability types of each kit reference.
	caps map[string][]string
	// puts records the requests of PUT /v1/kits/grants.
	puts []api.KitGrantRequest
}

// kitGrantStates holds the kit grant data of each fake daemon. Server
// has no field for it, so the fake keeps it here. A weak pointer is the
// key, so the data goes away with the server.
var kitGrantStates struct {
	mu sync.Mutex
	m  map[weak.Pointer[Server]]*kitGrantState
}

// kitState returns the kit grant data of s. It makes the data on the
// first call.
func (s *Server) kitState() *kitGrantState {
	wp := weak.Make(s)
	kitGrantStates.mu.Lock()
	defer kitGrantStates.mu.Unlock()
	if st := kitGrantStates.m[wp]; st != nil {
		return st
	}
	if kitGrantStates.m == nil {
		kitGrantStates.m = map[weak.Pointer[Server]]*kitGrantState{}
	}
	st := &kitGrantState{grants: map[string]api.KitGrant{}, agents: map[string]string{}, caps: map[string][]string{}}
	kitGrantStates.m[wp] = st
	runtime.AddCleanup(s, func(wp weak.Pointer[Server]) {
		kitGrantStates.mu.Lock()
		delete(kitGrantStates.m, wp)
		kitGrantStates.mu.Unlock()
	}, wp)
	return st
}

// SetKitGrants replaces the stored kit grants. Do not call it between
// Lock and Unlock.
func (s *Server) SetKitGrants(grants ...api.KitGrant) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.kitState()
	st.grants = make(map[string]api.KitGrant, len(grants))
	for _, g := range grants {
		st.grants[g.Id] = g
	}
}

// KitGrants returns the stored kit grants, sorted by identity. Do not
// call it between Lock and Unlock.
func (s *Server) KitGrants() []api.KitGrant {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sortedKitGrants(s.kitState())
}

// SetKitCapabilities sets the capability types of the kit reference
// ref, for example "volume@1". PUT /v1/kits/grants checks its accept
// list against these types. Do not call it between Lock and Unlock.
func (s *Server) SetKitCapabilities(ref string, types ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kitState().caps[ref] = slices.Clone(types)
}

// KitGrantRequests returns the requests of PUT /v1/kits/grants that the
// fake read, in order. Do not call it between Lock and Unlock.
func (s *Server) KitGrantRequests() []api.KitGrantRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.kitState().puts)
}

// sortedKitGrants returns the grants of st, sorted by identity and ID.
func sortedKitGrants(st *kitGrantState) []api.KitGrant {
	out := make([]api.KitGrant, 0, len(st.grants))
	for _, g := range st.grants {
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b api.KitGrant) int {
		if c := strings.Compare(a.Identity, b.Identity); c != 0 {
			return c
		}
		return strings.Compare(a.Id, b.Id)
	})
	return out
}

// ListKitGrants implements api.ServerInterface.
func (s *Server) ListKitGrants(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, api.KitGrantList{Items: sortedKitGrants(s.kitState())})
}

// PutKitGrant implements api.ServerInterface.
func (s *Server) PutKitGrant(w http.ResponseWriter, r *http.Request, _ api.PutKitGrantParams) {
	var body api.KitGrantRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the request body is not a valid kit grant request", "")
		return
	}
	refs := make([]string, 0, len(body.Kits))
	for _, k := range body.Kits {
		refs = append(refs, k.Ref)
	}
	if e := checkFakeKitRefs(refs); e != nil {
		writeAPIError(w, e)
		return
	}
	reject := deref(body.RejectCapabilities)
	if len(reject) > fakeMaxRejects {
		writeAPIError(w, kitInvalid(fmt.Sprintf("%d capability types are turned off; the limit is %d", len(reject), fakeMaxRejects)))
		return
	}
	if body.Accept != nil && len(*body.Accept) > fakeMaxRejects {
		writeAPIError(w, kitInvalid(fmt.Sprintf("the accept list has %d types; the limit is %d", len(*body.Accept), fakeMaxRejects)))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.kitState()
	st.puts = append(st.puts, body)
	if body.Accept != nil {
		accept := map[string]bool{}
		for _, t := range shortKitTypes(*body.Accept) {
			accept[t] = true
		}
		rejected := map[string]bool{}
		for _, t := range shortKitTypes(reject) {
			rejected[t] = true
		}
		var missing []string
		for _, ref := range refs {
			for _, t := range shortKitTypes(st.caps[ref]) {
				if !accept[t] && !rejected[t] {
					missing = append(missing, t)
				}
			}
		}
		if len(missing) > 0 {
			slices.Sort(missing)
			missing = slices.Compact(missing)
			writeError(w, http.StatusConflict, "conflict",
				"the kits need capability types that are not in the accept list: "+strings.Join(missing, ", "),
				"Inspect the kits again, and check the new capabilities.")
			return
		}
	}
	g := storeFakeKitGrant(st, refs, "", reject)
	st.agents[g.Id] = cmp.Or(deref(body.Agent), "shell")
	writeJSON(w, http.StatusOK, g)
}

// kitGrantError returns the error of a daemon with the approvals off for
// kits that no grant covers, or nil. As in the daemon, a grant for mixin kits
// covers only the agent of its request. The caller holds s.mu.
func (s *Server) kitGrantError(agent string, kits []api.KitRefArgs) *api.Error {
	if !s.KitsNeedGrant || len(kits) == 0 {
		return nil
	}
	refs := make([]string, 0, len(kits))
	ids := make([]string, 0, len(kits))
	for _, k := range kits {
		refs = append(refs, k.Ref)
		ids = append(ids, fakeKitIdentity(k.Ref))
	}
	slices.Sort(ids)
	st, id := s.kitState(), fakeGrantID(ids)
	if _, ok := st.grants[id]; ok && (st.agents[id] == "" || st.agents[id] == cmp.Or(agent, "shell")) {
		return nil
	}
	reason, hint := "kit_approval_required", "Check the permissions, and approve the kits with: sandpit kit grant "+strings.Join(refs, " ")
	return &api.Error{Code: "forbidden", Reason: &reason, Hint: &hint,
		Message: "the kits ask for 2 permissions that no grant covers, and approvals are off"}
}

// storeFakeKitGrant stores a grant for the kits refs, and returns it. A
// grant with the same identity is replaced. When refs is empty, the
// grant has the identity identity.
func storeFakeKitGrant(st *kitGrantState, refs []string, identity string, reject []string) api.KitGrant {
	type kit struct{ id, ref string }
	var ks []kit
	for _, ref := range refs {
		ks = append(ks, kit{fakeKitIdentity(ref), ref})
	}
	slices.SortFunc(ks, func(a, b kit) int { return strings.Compare(a.id, b.id) })
	ids := make([]string, 0, len(ks))
	shown := make([]string, 0, len(ks))
	for _, k := range ks {
		sum := sha256.Sum256([]byte(k.ref))
		ids = append(ids, k.id)
		shown = append(shown, k.id+"@sha256:"+hex.EncodeToString(sum[:]))
	}
	if len(ks) == 0 {
		ids = []string{identity}
		shown = []string{identity}
	}
	g := api.KitGrant{
		Id:         fakeGrantID(ids),
		Identity:   strings.Join(shown, " + "),
		Surface:    map[string]any{},
		ApprovedAt: time.Now().UTC(),
	}
	if rejected := shortKitTypes(reject); len(rejected) > 0 {
		g.Rejected = &rejected
	}
	st.grants[g.Id] = g
	return g
}

// DeleteKitGrant implements api.ServerInterface.
func (s *Server) DeleteKitGrant(w http.ResponseWriter, _ *http.Request, id string) {
	if !fakeGrantIDValid(id) {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("a kit grant ID has %d lowercase hex digits", fakeGrantIDLen), fakeGrantsHint)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.kitState()
	if _, ok := st.grants[id]; !ok {
		writeError(w, http.StatusNotFound, "not_found", "no kit grant has the ID "+id, fakeGrantsHint)
		return
	}
	delete(st.grants, id)
	w.WriteHeader(http.StatusNoContent)
}

// answerKitApproval answers the approval id when it is a kit approval, and
// returns true when it wrote the answer. AnswerApproval calls it with s.mu
// held, after it reads the body. A reject list on another approval gives
// 400.
func (s *Server) answerKitApproval(w http.ResponseWriter, id string, a api.ApprovalAnswer) bool {
	i := slices.IndexFunc(s.Approvals, func(ap api.Approval) bool { return ap.Id == id })
	if i < 0 {
		return false
	}
	ap := s.Approvals[i]
	if ap.Kind == nil || *ap.Kind != api.ApprovalKindKit {
		if a.Reject != nil && len(*a.Reject) > 0 {
			writeError(w, http.StatusBadRequest, "invalid_argument", "only a kit approval takes a reject list", "")
			return true
		}
		return false
	}
	reject, e := checkFakeKitAnswer(ap, a)
	if e != nil {
		writeAPIError(w, e)
		return true
	}
	s.Answers[id] = a
	ap.State = api.ApprovalStateDenied
	if a.Decision == api.ApprovalAnswerDecisionAllow {
		ap.State = api.ApprovalStateAllowed
		if a.Scope != nil && *a.Scope == api.ApprovalAnswerScopeAlways && ap.Kit != nil {
			storeFakeKitGrant(s.kitState(), deref(ap.Kit.Refs), ap.Kit.Identity, reject)
		}
	}
	s.Approvals = append(s.Approvals[:i], s.Approvals[i+1:]...)
	writeJSON(w, http.StatusOK, ap)
	return true
}

// checkFakeKitAnswer checks the answer a of the kit approval ap, as the
// daemon does. It returns the rejected types.
func checkFakeKitAnswer(ap api.Approval, a api.ApprovalAnswer) ([]string, *api.Error) {
	invalid := func(msg, hint string) *api.Error {
		e := &api.Error{Code: "invalid_argument", Message: msg}
		if hint != "" {
			e.Hint = &hint
		}
		return e
	}
	switch a.Decision {
	case api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerDecisionDeny:
	default:
		return nil, invalid(fmt.Sprintf("decision must be allow or deny, not %q", a.Decision), "")
	}
	scope := api.ApprovalAnswerScopeOnce
	if a.Scope != nil {
		scope = *a.Scope
	}
	switch scope {
	case api.ApprovalAnswerScopeOnce, api.ApprovalAnswerScopeAlways:
	case api.ApprovalAnswerScopeSandbox:
		return nil, invalid("a kit approval takes the scope once or always, not sandbox",
			`To allow this create only, answer with the scope "once". To store a grant for the kits, answer with the scope "always".`)
	default:
		return nil, invalid(fmt.Sprintf("scope must be once or always, not %q", scope), "")
	}
	if a.Decision == api.ApprovalAnswerDecisionDeny && scope != api.ApprovalAnswerScopeOnce {
		return nil, invalid(fmt.Sprintf("a deny answers this request only, so its scope must be once, not %q", scope),
			"The next create with these kits asks again.")
	}
	reject := deref(a.Reject)
	if len(reject) == 0 {
		return nil, nil
	}
	if a.Decision == api.ApprovalAnswerDecisionDeny {
		return nil, invalid("only an allow can turn off optional capabilities", "")
	}
	if len(reject) > fakeMaxKitReject {
		return nil, invalid(fmt.Sprintf("the answer turns off %d capability types; the limit is %d", len(reject), fakeMaxKitReject), "")
	}
	optional := map[string]bool{}
	if ap.Kit != nil {
		for _, c := range deref(ap.Kit.Optional) {
			optional[strings.TrimPrefix(c.Type, fakeKitNamespace)] = true
		}
	}
	for _, t := range shortKitTypes(reject) {
		if !optional[t] {
			return nil, invalid(fmt.Sprintf("invalid answer: %q is not the type of an optional capability of this approval", t), "")
		}
	}
	return reject, nil
}

// checkFakeKitRefs checks the kit references of a grant request.
func checkFakeKitRefs(refs []string) *api.Error {
	switch {
	case len(refs) == 0:
		return kitInvalid("kits must name at least one kit")
	case len(refs) > fakeMaxKits:
		return kitInvalid(fmt.Sprintf("%d kits are given; the limit is %d", len(refs), fakeMaxKits))
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		if ref == "" || len(ref) > 4096 || strings.ContainsFunc(ref, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return kitInvalid("a kit reference is not valid")
		}
		id := fakeKitIdentity(ref)
		if seen[id] {
			return kitInvalid("two kits have the same repository")
		}
		seen[id] = true
	}
	return nil
}

// kitInvalid returns a 400 error with the reason kit_invalid.
func kitInvalid(msg string) *api.Error {
	return &api.Error{Code: "invalid_argument", Message: msg, Reason: ptr(fakeReasonInvalid)}
}

// fakeKitIdentity returns the repository of the kit reference ref: the
// reference without its digest and its tag. The fake does not add the
// default registry, as the daemon does.
func fakeKitIdentity(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

// fakeGrantID returns the grant ID of the sorted kit identities ids, as
// the daemon makes it: the first hex digits of the SHA-256 of the JSON
// list.
func fakeGrantID(ids []string) string {
	data, _ := json.Marshal(ids)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:fakeGrantIDLen]
}

// fakeGrantIDValid tells if id has the form of a kit grant ID.
func fakeGrantIDValid(id string) bool {
	if len(id) != fakeGrantIDLen {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') })
}

// shortKitTypes returns the capability types without the namespace,
// sorted and with no duplicates.
func shortKitTypes(types []string) []string {
	out := make([]string, 0, len(types))
	for _, t := range types {
		out = append(out, strings.TrimPrefix(strings.TrimSpace(t), fakeKitNamespace))
	}
	slices.Sort(out)
	return slices.Compact(out)
}
