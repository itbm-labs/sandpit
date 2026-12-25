package clienttest

import (
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"weak"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The credential helpers. The fake keeps the helpers, their keys and the
// references in memory, and it runs no program. These are its rules:
//
//   - SetSecretHelpers sets the helper programs that the fake daemon
//     finds. SetSecretHelperKeys sets the keys of a helper.
//   - PUT /v1/secrets/{scope}/{name}/helper checks the body as the daemon
//     does. The helper must be one of SetSecretHelpers (else 404), and the
//     organisation policy must allow it (else 403 with the reason
//     org_locked). The name is a service of Services, or a custom secret
//     with a definition in CustomSecrets. An OAuth login answers 409. The
//     secret gets Helper and the store "helper:<name>", and its value
//     goes from SecretValues.
//   - A value write over a helper secret answers 409 conflict.
//   - SecretHelperRef returns the reference of a helper secret, so that a
//     test can check the key.
//   - An organisation policy that is active and has a list of helpers
//     allows only these helpers. A policy that is invalid or expired
//     allows no helper, as in the daemon.

// fakeHelperNameRE is the form of a helper name, as in the daemon.
var fakeHelperNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Limits of the credential helpers, as in the daemon.
const (
	fakeMaxHelperKey   = 4096
	fakeMinHelperCache = 10
	fakeMaxHelperCache = 24 * 60 * 60
)

// helperFakeState is the credential helper data of one fake daemon. s.mu
// guards it.
type helperFakeState struct {
	// helpers are the programs that the fake daemon finds.
	helpers []api.SecretHelper
	// keys are the keys of each helper.
	keys map[string][]api.SecretHelperKey
	// refs are the references by "scope/name".
	refs map[string]api.SecretHelperRef
}

// helperFakeStates holds the credential helper data of each fake daemon.
// Server has no field for it, so the fake keeps it here. A weak pointer is
// the key, so the data goes away with the server.
var helperFakeStates struct {
	mu sync.Mutex
	m  map[weak.Pointer[Server]]*helperFakeState
}

// helperState returns the credential helper data of s. It makes the data
// on the first call.
func (s *Server) helperState() *helperFakeState {
	wp := weak.Make(s)
	helperFakeStates.mu.Lock()
	defer helperFakeStates.mu.Unlock()
	if st := helperFakeStates.m[wp]; st != nil {
		return st
	}
	if helperFakeStates.m == nil {
		helperFakeStates.m = map[weak.Pointer[Server]]*helperFakeState{}
	}
	st := &helperFakeState{keys: map[string][]api.SecretHelperKey{}, refs: map[string]api.SecretHelperRef{}}
	helperFakeStates.m[wp] = st
	runtime.AddCleanup(s, func(wp weak.Pointer[Server]) {
		helperFakeStates.mu.Lock()
		delete(helperFakeStates.m, wp)
		helperFakeStates.mu.Unlock()
	}, wp)
	return st
}

// SetSecretHelpers sets the helper programs that the fake daemon finds,
// in the order of the list. Do not call it between Lock and Unlock.
func (s *Server) SetSecretHelpers(helpers ...api.SecretHelper) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.helperState().helpers = slices.Clone(helpers)
}

// SetSecretHelperKeys sets the keys of the helper name. Do not call it
// between Lock and Unlock.
func (s *Server) SetSecretHelperKeys(name string, keys ...api.SecretHelperKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.helperState().keys[name] = slices.Clone(keys)
}

// SecretHelperRef returns the reference of the helper secret name in
// scope. Do not call it between Lock and Unlock.
func (s *Server) SecretHelperRef(scope, name string) (api.SecretHelperRef, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := scope + "/" + name
	if sec, ok := s.Secrets[k]; !ok || sec.Helper == nil {
		return api.SecretHelperRef{}, false
	}
	ref, ok := s.helperState().refs[k]
	return ref, ok
}

// helperAllowedLocked tells if the organisation policy allows the helper
// name. s.mu must be held.
func (s *Server) helperAllowedLocked(name string) bool {
	p := s.orgState().policy
	switch p.State {
	case api.OrgPolicyStateInvalid, api.OrgPolicyStateExpired:
		return false
	case api.OrgPolicyStateActive:
		if p.Constraints != nil && p.Constraints.Helpers != nil && len(*p.Constraints.Helpers) > 0 {
			return slices.Contains(*p.Constraints.Helpers, name)
		}
	}
	return true
}

// helperNotAllowed is the error for a helper that the organisation policy
// does not allow.
func helperNotAllowed(name string) *api.Error {
	return &api.Error{Code: "forbidden", Reason: ptr("org_locked"),
		Message: fmt.Sprintf("credential helper %q: the organisation policy does not allow the credential helper", name),
		Hint:    ptr(fakeOrgHint)}
}

// helperNotFound is the error for a helper that the fake daemon does not
// find.
func helperNotFound(name string) *api.Error {
	return &api.Error{Code: "not_found",
		Message: fmt.Sprintf("credential helper %q: the helper program is not installed", name),
		Hint:    ptr("Put the program sandpit-credential-" + name + " in a folder of the setting credential_helpers.dirs.")}
}

// fakeHelperName returns the error for a helper name that is not valid,
// or nil.
func fakeHelperName(name string) *api.Error {
	if fakeHelperNameRE.MatchString(name) {
		return nil
	}
	return &api.Error{Code: "invalid_argument",
		Message: "helper must be the name of a credential helper: 1 to 32 lower case letters, digits and '-', that start with a letter or a digit",
		Hint:    ptr("List the helpers with: sandpit secret helpers ls")}
}

// fakeHelperKey tells if a key is valid, as in the daemon: 1 to 4096
// bytes of printable UTF-8.
func fakeHelperKey(key string) bool {
	if key == "" || len(key) > fakeMaxHelperKey || !utf8.ValidString(key) {
		return false
	}
	for _, r := range key {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// findHelperLocked returns the helper program name. s.mu must be held.
func (s *Server) findHelperLocked(name string) bool {
	return slices.ContainsFunc(s.helperState().helpers, func(h api.SecretHelper) bool { return h.Name == name })
}

// PutSecretHelper implements api.ServerInterface.
func (s *Server) PutSecretHelper(w http.ResponseWriter, r *http.Request, scope string, name string, _ api.PutSecretHelperParams) {
	var ref api.SecretHelperRef
	if !decodeKitBody(w, r, &ref) {
		return
	}
	if e := fakeHelperName(ref.Helper); e != nil {
		writeAPIError(w, e)
		return
	}
	if !fakeHelperKey(ref.Key) {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("key must have 1 to %d bytes of printable characters", fakeMaxHelperKey), "")
		return
	}
	if c := ref.CacheSeconds; c != nil && *c != 0 && (*c < fakeMinHelperCache || *c > fakeMaxHelperCache) {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("cache_seconds must be 0 or from %d to %d", fakeMinHelperCache, fakeMaxHelperCache), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := scope + "/" + name
	var svc *api.Service
	for i := range s.Services {
		if s.Services[i].Name == name {
			svc = &s.Services[i]
		}
	}
	spec, custom := s.CustomSecrets[k]
	if svc == nil && !custom {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("%s is not a built-in credential service, and the scope %s has no custom secret with this name", name, scope),
			"Define the custom secret with: sandpit secret set-custom "+name+" --host HOST --helper "+ref.Helper+" --key KEY"+fakeScopeFlag(scope))
		return
	}
	if old, ok := s.Secrets[k]; ok && old.Helper == nil && old.Oauth != nil {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("the secret %s in the scope %s is an OAuth login", name, scope),
			"Remove the login first with: sandpit secret rm "+name+fakeScopeFlag(scope))
		return
	}
	if !s.helperAllowedLocked(ref.Helper) {
		writeAPIError(w, helperNotAllowed(ref.Helper))
		return
	}
	if !s.findHelperLocked(ref.Helper) {
		writeAPIError(w, helperNotFound(ref.Helper))
		return
	}
	now := time.Now().UTC()
	helper := ref.Helper
	sec := api.Secret{Scope: scope, Name: name, Kind: api.SecretKindCustom, UpdatedAt: &now,
		Helper: &helper, Store: ptr("helper:" + helper)}
	if svc != nil {
		sec.Kind = api.SecretKindService
		sec.Hosts = ptr(slices.Clone(svc.Hosts))
		if len(svc.Env) > 0 {
			sec.Env = ptr(slices.Clone(svc.Env))
		}
	} else {
		sec.Hosts, sec.Places = ptr(customHosts(spec)), spec.Places
		if env := customEnv(spec); len(env) > 0 {
			sec.Env = &env
		}
	}
	if ref.CacheSeconds != nil && *ref.CacheSeconds == 0 {
		ref.CacheSeconds = nil
	}
	if st, ok := s.HelperStates[k]; ok {
		sec.Status = &st
	}
	s.Secrets[k] = sec
	delete(s.SecretValues, k)
	s.helperState().refs[k] = ref
	sec.Sandboxes = s.credentialSandboxes()
	writeJSON(w, http.StatusOK, sec)
}

// fakeScopeFlag returns the --sandbox option of a CLI hint for a scope,
// or "".
func fakeScopeFlag(scope string) string {
	if scope == "global" {
		return ""
	}
	if a, ok := strings.CutPrefix(scope, "account_"); ok {
		return " --account " + a
	}
	return " --sandbox " + scope
}

// ListSecretHelpers implements api.ServerInterface. It lists the helpers
// that the organisation policy allows.
func (s *Server) ListSecretHelpers(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := api.SecretHelperList{Items: []api.SecretHelper{}}
	for _, h := range s.helperState().helpers {
		if s.helperAllowedLocked(h.Name) {
			out.Items = append(out.Items, h)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ListSecretHelperKeys implements api.ServerInterface.
func (s *Server) ListSecretHelperKeys(w http.ResponseWriter, _ *http.Request, name string) {
	if e := fakeHelperName(name); e != nil {
		writeAPIError(w, e)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.helperAllowedLocked(name) {
		writeAPIError(w, helperNotAllowed(name))
		return
	}
	if !s.findHelperLocked(name) {
		writeAPIError(w, helperNotFound(name))
		return
	}
	out := api.SecretHelperKeyList{Items: slices.Clone(s.helperState().keys[name])}
	if out.Items == nil {
		out.Items = []api.SecretHelperKey{}
	}
	writeJSON(w, http.StatusOK, out)
}

// refuseHelperSecret returns the answer for a value write over a secret
// that a credential helper gives, or nil. PutSecret calls it with s.mu
// held, after it reads the value and before it changes anything.
func (s *Server) refuseHelperSecret(scope, name string) *api.Error {
	sec, ok := s.Secrets[scope+"/"+name]
	if !ok || sec.Helper == nil {
		return nil
	}
	return &api.Error{Code: "conflict",
		Message: fmt.Sprintf("the secret %s in the scope %s gets its value from the credential helper %s, so it takes no value", name, scope, *sec.Helper),
		Hint:    ptr("To give it a value, remove the secret first with: sandpit secret rm " + name + fakeScopeFlag(scope))}
}
