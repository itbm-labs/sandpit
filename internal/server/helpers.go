package server

import (
	"cmp"
	"errors"
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The credential helpers.
//
// A helper secret gets its value from a credential helper: a program named
// sandpit-credential-<name> on the host of the daemon. The daemon wraps
// its secret store in a secrets.HelperStore (internal/daemon/run.go), and
// the server finds it with a type assertion on Options.Secrets
// (secrets.HelperLister). With a store that has no helpers, the endpoints
// answer 501 not_implemented.
//
//   - PUT /v1/secrets/{scope}/{name}/helper makes a secret a helper secret.
//     The name is a built-in service, or a custom secret that has a
//     definition in the scope. The daemon removes the value that the store
//     has for the secret.
//   - GET /v1/secret-helpers lists the helper programs that the daemon
//     finds and that the organisation policy allows.
//   - GET /v1/secret-helpers/{name}/keys runs the verb list of a helper.
//     Key names can tell what the secrets are, so the route needs the
//     scope admin.
//   - A value write over a helper secret answers 409 conflict
//     (refuseHelperSecret).
//
// The key of a helper secret never goes in a log, an event or an error.
// No answer has a value.

// helperStorePrefix starts Secret.store of a helper secret, for example
// "helper:vault".
const helperStorePrefix = "helper:"

// errNoHelpers is the answer of the helper endpoints when the secret store
// of the daemon cannot use credential helpers.
func errNoHelpers() *apiError {
	return newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
		"credential helpers are not available: the secret store of the daemon cannot use them")
}

// helperStore returns the credential helpers of the secret store, or nil
// when the store has none.
func (s *server) helperStore() secrets.HelperLister {
	h, _ := s.opts.Secrets.(secrets.HelperLister)
	return h
}

// PutSecretHelper implements api.ServerInterface.
func (s *server) PutSecretHelper(w http.ResponseWriter, r *http.Request, scope string, name string, _ api.PutSecretHelperParams) {
	hs := s.helperStore()
	if hs == nil {
		s.writeError(w, r, errNoHelpers())
		return
	}
	var body api.SecretHelperRef
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	ref, err := helperRefOf(body)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	custom, err := secretName(name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	sc, err := s.secretScope(r, scope, true)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	ref.Scope, ref.Name = sc, name
	entry, err := s.setHelper(hs, ref, custom)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The log has the helper, never the key.
	s.log.Info("secret helper set", "scope", sc, "name", name, "helper", ref.Helper, "cache", ref.CacheTTL.String())
	status, warnings := s.checkHelper(entry, custom)
	out := s.helperSecret(entry)
	if status != nil {
		out.Status = status
	}
	out.Sandboxes = apiCredentialSandboxes(s.pushCredential(r.Context(), sandbox.CredentialChange{Scope: sc, Name: name, Custom: custom}))
	if len(warnings) > 0 {
		out.Warnings = &warnings
	}
	writeJSON(w, http.StatusOK, out)
}

// setHelper checks the reference against the secret and the definitions, and
// saves it.
func (s *server) setHelper(hs secrets.HelperLister, ref secrets.HelperRef, custom bool) (secrets.Entry, error) {
	// The lock keeps the definition of a custom secret while the
	// reference changes, as for a value.
	s.customMu.Lock()
	defer s.customMu.Unlock()
	if custom {
		if e := refuseAccount(ref.Scope); e != nil {
			return secrets.Entry{}, e
		}
		if _, ok := s.opts.CustomSecrets.Get(ref.Scope, ref.Name); !ok {
			return secrets.Entry{}, invalid("%s is not a built-in credential service, and the scope %s has no custom secret with this name", ref.Name, ref.Scope).
				withHint(setCustomHelperHint(ref.Scope, ref.Name, ref.Helper))
		}
	} else if e := s.refuseOAuthRecord(hs, ref.Scope, ref.Name); e != nil {
		return secrets.Entry{}, e
	}
	if e := s.helperLimit(hs, ref.Scope, ref.Name); e != nil {
		return secrets.Entry{}, e
	}
	entry, err := hs.SetHelper(ref)
	if err != nil {
		return secrets.Entry{}, helperAPIError(err)
	}
	return entry, nil
}

// helperRefOf checks the body of PUT /v1/secrets/{scope}/{name}/helper and
// returns the reference with no scope and no name. The errors never have
// the key.
func helperRefOf(body api.SecretHelperRef) (secrets.HelperRef, error) {
	if !credhelper.ValidName(body.Helper) {
		return secrets.HelperRef{}, invalid("helper must be the name of a credential helper: 1 to %d lower case letters, digits and '-', that start with a letter or a digit", credhelper.MaxNameLen).
			withHint("List the helpers with: sandpit secret helpers ls")
	}
	if !credhelper.ValidKey(body.Key) {
		return secrets.HelperRef{}, invalid("key must have 1 to %d bytes of printable characters", credhelper.MaxKeyLen)
	}
	ref := secrets.HelperRef{Helper: body.Helper, Key: body.Key}
	if body.CacheSeconds != nil && *body.CacheSeconds != 0 {
		n := *body.CacheSeconds
		lo, hi := int(credhelper.MinCacheTTL/time.Second), int(credhelper.MaxCacheTTL/time.Second)
		if n < lo || n > hi {
			return secrets.HelperRef{}, invalid("cache_seconds must be 0 or from %d to %d", lo, hi)
		}
		ref.CacheTTL = time.Duration(n) * time.Second
	}
	return ref, nil
}

// setCustomHelperHint is the hint for a helper secret of a custom secret
// with no definition.
func setCustomHelperHint(scope, name, helper string) string {
	return "Define the custom secret with: sandpit secret set-custom " + name + " --host HOST --helper " + helper + " --key KEY" + scopeFlag(scope)
}

// scopeFlag returns the --sandbox or --account option of a CLI hint for a
// scope, or "".
func scopeFlag(scope string) string { return secrets.ScopeFlag(scope) }

// refuseOAuthRecord returns a conflict when the secret of a service is an
// OAuth login, or nil. The removal of a login revokes the tokens at the
// provider (DeleteSecret), so the user removes the login first. It does
// not read a helper secret, so that no helper runs.
func (s *server) refuseOAuthRecord(hs secrets.HelperLister, scope, name string) *apiError {
	svc, ok := credentials.LookupService(name)
	if !ok || svc.OAuth == "" {
		return nil
	}
	if _, ok := hs.HelperRef(scope, name); ok {
		return nil
	}
	v, err := s.opts.Secrets.Get(scope, name)
	if err != nil {
		return nil
	}
	defer clear(v)
	if !oauth.IsToken(v) {
		return nil
	}
	return conflict("the secret %s in the scope %s is an OAuth login", name, scope).
		withHint("Remove the login first with: sandpit secret rm " + name + scopeFlag(scope))
}

// helperSecret returns the API model of a helper secret, as apiSecret
// does. It does not read the value, so that no helper runs.
func (s *server) helperSecret(e secrets.Entry) api.Secret {
	out := api.Secret{Scope: e.Scope, Name: e.Name, Kind: secretKindCustom, Status: s.secretStatus(e)}
	if svc, ok := credentials.LookupService(e.Name); ok {
		out.Kind = secretKindService
		out.Hosts = slicePtr(svc.Hosts)
		out.Env = slicePtr(svc.EnvVars)
	} else if c, ok := s.opts.CustomSecrets.Get(e.Scope, e.Name); ok {
		fillCustom(&out, c)
		if c.UpdatedAt.After(e.UpdatedAt) {
			e.UpdatedAt = c.UpdatedAt
		}
	}
	if !e.UpdatedAt.IsZero() {
		t := e.UpdatedAt
		out.UpdatedAt = &t
	}
	fillSecretHelper(&out, e)
	return out
}

// ListSecretHelpers implements api.ServerInterface. The daemon runs the
// verb version of each helper program that it finds. A program that the
// daemon does not run, because it is not safe, has no version and has the
// reason in problem. Only an admin gets the reason with the host paths, for
// example the target of a link.
func (s *server) ListSecretHelpers(w http.ResponseWriter, r *http.Request) {
	hs := s.helperStore()
	if hs == nil {
		s.writeError(w, r, errNoHelpers())
		return
	}
	list := hs.Helpers(r.Context())
	out := api.SecretHelperList{Items: make([]api.SecretHelper, 0, len(list))}
	for _, h := range list {
		switch {
		case h.Problem != "":
			s.log.Warn("credential helper: the daemon does not run the program", "helper", h.Name, "problem", h.Problem)
		case h.VersionError != "":
			s.log.Warn("credential helper: the verb version failed", "helper", h.Name, "error", h.VersionError)
		}
		problem := h.Problem
		if problem != "" && !isAdmin(r) {
			problem = cmp.Or(h.Reason, "the program or its folder is not safe")
		}
		out.Items = append(out.Items, api.SecretHelper{Name: h.Name, Path: h.Path, Version: ptrIf(h.Version),
			Problem: ptrIf(pluginText(problem, maxPluginText))})
	}
	writeJSON(w, http.StatusOK, out)
}

// ListSecretHelperKeys implements api.ServerInterface. The keys and their
// descriptions come from the helper. The credhelper package checks the
// keys and cleans the descriptions.
func (s *server) ListSecretHelperKeys(w http.ResponseWriter, r *http.Request, name string) {
	hs := s.helperStore()
	if hs == nil {
		s.writeError(w, r, errNoHelpers())
		return
	}
	if !credhelper.ValidName(name) {
		s.writeError(w, r, invalid("the name of a credential helper has 1 to %d lower case letters, digits and '-', and starts with a letter or a digit", credhelper.MaxNameLen).
			withHint("List the helpers with: sandpit secret helpers ls"))
		return
	}
	keys, err := hs.HelperKeys(r.Context(), name)
	if err != nil {
		s.writeError(w, r, helperAPIError(err))
		return
	}
	out := api.SecretHelperKeyList{Items: make([]api.SecretHelperKey, 0, len(keys))}
	for _, k := range keys {
		out.Items = append(out.Items, api.SecretHelperKey{Key: k.Key, Description: ptrIf(k.Description)})
	}
	// The log has the number of keys, never a key.
	s.log.Info("credential helper keys listed", "helper", name, "keys", len(keys))
	writeJSON(w, http.StatusOK, out)
}

// helperAPIError maps an error of a credential helper or of the helper
// store to an API error. The texts of these errors never have the key,
// the value or the output of a helper. A hint can have host paths, for
// example the path of a program that is not safe: it goes to the API
// client only.
func helperAPIError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	msg := err.Error()
	var e *apiError
	switch {
	case errors.Is(err, secrets.ErrHelperNotAllowed):
		return forbidden("%s", msg).withReason(sandbox.ReasonOrgLocked).withHint(orgLockedHint)
	case errors.Is(err, credhelper.ErrNoHelper), errors.Is(err, credhelper.ErrNotFound):
		e = notFound("%s", msg)
	case errors.Is(err, credhelper.ErrInvalid), errors.Is(err, credhelper.ErrBadRequest):
		e = invalid("%s", msg)
	case errors.Is(err, credhelper.ErrUnsafe), errors.Is(err, credhelper.ErrNeedsLogin):
		e = conflict("%s", msg)
	case errors.Is(err, credhelper.ErrTimeout), errors.Is(err, credhelper.ErrFailed),
		errors.Is(err, credhelper.ErrBadOutput):
		e = unavailable("%s", msg)
	default:
		return toAPIError(err)
	}
	var h interface{ ErrorHint() string }
	if errors.As(err, &h) {
		e.Hint = h.ErrorHint()
	}
	return e
}

// fillSecretHelper sets the helper of a helper secret, and its store
// "helper:<name>". The secret conversion calls it.
func fillSecretHelper(out *api.Secret, e secrets.Entry) {
	traceHook("fillSecretHelper")
	if e.Helper == "" {
		return
	}
	h := e.Helper
	out.Helper = &h
	out.Store = ptr(helperStorePrefix + h)
}

// isHelperSecret tells if the secret name in scope gets its value from a
// credential helper. DeleteSecret then removes only the link, with no
// OAuth revoke: it does not run the helper, so that a helper that fails
// does not stop the removal, and an OAuth record in the password manager
// is not revoked.
func (s *server) isHelperSecret(scope, name string) bool {
	hs := s.helperStore()
	if hs == nil {
		return false
	}
	_, ok := hs.HelperRef(scope, name)
	return ok
}

// helperLimit returns a conflict when the secret scope/name is not a
// helper secret yet and the daemon has secrets.MaxHelperRefs helper
// secrets, or nil. The store makes the same check, but its error has no
// status.
func (s *server) helperLimit(hs secrets.HelperLister, scope, name string) *apiError {
	if _, ok := hs.HelperRef(scope, name); ok {
		return nil
	}
	list, err := s.opts.Secrets.List()
	if err != nil {
		return nil
	}
	n := 0
	for _, e := range list {
		if e.Helper != "" {
			n++
		}
	}
	if n < secrets.MaxHelperRefs {
		return nil
	}
	return conflict("there are already %d helper secrets, which is the limit", secrets.MaxHelperRefs).
		withHint("Remove a helper secret with: sandpit secret rm NAME")
}

// refuseHelperSecret returns the answer for a value write over a secret
// that a credential helper gives (409 conflict), or nil. PutSecret calls
// it after it checks the scope.
func (s *server) refuseHelperSecret(scope, name string) *apiError {
	traceHook("refuseHelperSecret")
	hs := s.helperStore()
	if hs == nil {
		return nil
	}
	ref, ok := hs.HelperRef(scope, name)
	if !ok {
		return nil
	}
	return conflict("the secret %s in the scope %s gets its value from the credential helper %s, so it takes no value", name, scope, ref.Helper).
		withHint("To give it a value, remove the secret first with: sandpit secret rm " + name + scopeFlag(scope))
}
