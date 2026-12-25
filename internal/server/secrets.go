package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Secret kinds of the API model.
const (
	secretKindService = "service"
	secretKindCustom  = "custom"
)

// apiSecret returns the API model of a secret entry. For a custom secret
// with a definition, it adds the host and the guest variables of the
// definition. It never returns a value.
func (s *server) apiSecret(e secrets.Entry) api.Secret {
	out := api.Secret{Scope: e.Scope, Name: e.Name, Kind: secretKindCustom, Store: ptrIf(s.opts.Secrets.Backend())}
	out.Status = s.secretStatus(e)
	if svc, ok := credentials.LookupService(e.Name); ok {
		out.Kind = secretKindService
		out.Hosts = slicePtr(svc.Hosts)
		out.Env = slicePtr(svc.EnvVars)
		// A helper secret is never an OAuth login. The server does not
		// read its value, so that no credential helper runs for a list.
		if svc.OAuth != "" && e.Helper == "" {
			out.Oauth = s.secretOAuth(e.Scope, e.Name)
		}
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

// secretOAuth returns the API model of the OAuth record of a secret, or nil
// when the value is an API key or cannot be read. It reads the value, and
// keeps no token. A record keeps the kind service (Secret.oauth tells that
// it is a login).
func (s *server) secretOAuth(scope, name string) *api.SecretOAuth {
	v, err := s.opts.Secrets.Get(scope, name)
	if err != nil {
		return nil
	}
	defer clear(v)
	if !oauth.IsToken(v) {
		return nil
	}
	tok, err := oauth.ParseToken(v)
	if err != nil {
		s.log.Debug("an OAuth record does not parse", "scope", scope, "name", name)
		return nil
	}
	return apiSecretOAuth(tok)
}

// apiCustom returns the API model of the definition of a custom secret
// that has no value in the secret store.
func apiCustom(c credentials.Custom) api.Secret {
	out := api.Secret{Scope: c.Scope, Name: c.Name, Kind: secretKindCustom}
	fillCustom(&out, c)
	if !c.UpdatedAt.IsZero() {
		t := c.UpdatedAt
		out.UpdatedAt = &t
	}
	return out
}

// fillCustom writes the definition of a custom secret into its API model.
func fillCustom(out *api.Secret, c credentials.Custom) {
	out.Hosts = slicePtr(c.Hosts)
	out.Env = slicePtr(c.Env)
	places := make([]api.SecretPlace, len(c.Places))
	for i, p := range c.Places {
		places[i] = api.SecretPlace(p)
	}
	out.Places = &places
}

func (s *server) ListSecrets(w http.ResponseWriter, r *http.Request) {
	list, err := s.opts.Secrets.List()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := make([]api.Secret, 0, len(list))
	have := make(map[[2]string]bool, len(list))
	for _, e := range list {
		if e.Scope == secrets.ScopeSystem {
			continue
		}
		out = append(out, s.apiSecret(e))
		have[[2]string{e.Scope, e.Name}] = true
	}
	// A definition with no value is listed too, so that the user can see
	// it and remove it.
	for _, c := range s.opts.CustomSecrets.List() {
		if !have[[2]string{c.Scope, c.Name}] {
			out = append(out, apiCustom(c))
		}
	}
	slices.SortStableFunc(out, func(a, b api.Secret) int {
		if c := strings.Compare(a.Scope, b.Scope); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	writeJSON(w, http.StatusOK, out)
}

// secretScope checks the scope of a secret: "global", an account or a
// sandbox. It returns the sandbox name for a sandbox ID. With mustExist, the sandbox
// must exist; else an unknown scope name is kept, so that secrets of a
// removed sandbox can be removed.
func (s *server) secretScope(r *http.Request, scope string, mustExist bool) (string, error) {
	switch {
	case scope == secrets.ScopeGlobal:
		return scope, nil
	case scope == secrets.ScopeSystem:
		return "", invalid("the system scope holds daemon secrets; use global or a sandbox name")
	case !secrets.ValidName(scope):
		return "", invalid("the scope must be global, a sandbox name, or account_ and the name of an account")
	}
	if _, ok := secrets.ScopeAccount(scope); ok {
		return scope, nil
	}
	if s.mgr == nil {
		if mustExist {
			return "", unavailable("the sandbox manager is not available, so only the global scope works")
		}
		return scope, nil
	}
	sb, err := s.mgr.Lookup(scope)
	if err != nil {
		ae := toAPIError(err)
		if ae.Status == http.StatusNotFound {
			if !mustExist {
				return scope, nil
			}
			return "", notFound("no sandbox %q: the scope must be global or the name of a sandbox", scope).
				withHint("List the sandboxes with: sandpit ls")
		}
		return "", ae
	}
	return sb.Name, nil
}

// secretName checks the name of a secret for a PUT: an available
// built-in service, or a valid name for a custom secret. custom is true
// for a name that is not a built-in service.
func secretName(name string) (custom bool, err error) {
	svc, ok := credentials.LookupService(name)
	switch {
	case ok && !svc.Available():
		return false, unavailableFeature("The " + name + " credential service")
	case ok:
		return false, nil
	case !secrets.ValidName(name):
		return false, invalid("the secret name must be a credential service, for example anthropic, or the name of a custom secret: 1 to 128 letters, digits, '.', '_' and '-' that start with a letter or a digit").
			withHint("List the services with: sandpit services")
	}
	return true, nil
}

// refuseAccount returns the answer for a secret that is not of a built-in
// service in the scope of an account, or nil. A custom secret has its own
// name, so it needs no account.
func refuseAccount(scope string) *apiError {
	if a, ok := secrets.ScopeAccount(scope); ok {
		return invalid("the account %s can have only the secrets of the built-in services", a).
			withHint("Give the custom secret another name, and define it with no --account.")
	}
	return nil
}

func (s *server) PutSecret(w http.ResponseWriter, r *http.Request, scope string, name string, params api.PutSecretParams) {
	var body struct {
		Value     *string               `json:"value"`
		KeepValue *bool                 `json:"keep_value"`
		Custom    *api.CustomSecretSpec `json:"custom"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	_, service := credentials.LookupService(name)
	dryRun := deref(params.DryRun)
	if dryRun && (body.Custom != nil || deref(body.Value) == "" || !service) {
		s.checkSecret(w, r, scope, name, body.Custom)
		return
	}
	if deref(body.KeepValue) {
		if body.Custom == nil || deref(body.Value) != "" {
			s.writeError(w, r, invalid("keep_value goes with custom, and with an empty value"))
			return
		}
		s.putCustomSecret(w, r, scope, name, nil, *body.Custom)
		return
	}
	if body.Value == nil || *body.Value == "" {
		s.writeError(w, r, invalid("value is required and must not be empty"))
		return
	}
	value := []byte(*body.Value)
	defer clear(value)
	if len(value) > secrets.MaxValueSize {
		s.writeError(w, r, invalid("the secret value is larger than %d bytes", secrets.MaxValueSize))
		return
	}
	if strings.TrimSpace(*body.Value) == "" {
		s.writeError(w, r, invalid("the secret value has only white space"))
		return
	}
	if body.Custom != nil {
		s.putCustomSecret(w, r, scope, name, value, *body.Custom)
		return
	}
	custom, err := secretName(name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if custom {
		s.putCustomValue(w, r, scope, name, value)
		return
	}
	if svc, ok := credentials.LookupService(name); ok && svc.ValueFormat == credentials.ValueAWS {
		// The proxy signs with the parts of the key, so the value must be
		// a complete key. The stored form is the canonical JSON.
		key, err := credentials.ParseAWSSecret(value)
		if err != nil {
			s.writeError(w, r, invalid("%s", err.Error()).
				withHint(`Run "sandpit secret set aws" in a terminal, or give the output of "aws configure export-credentials --format process" on stdin.`))
			return
		}
		enc, err := credentials.EncodeAWSSecret(key)
		if err != nil {
			s.writeError(w, r, invalid("%s", err.Error()))
			return
		}
		defer clear(enc)
		value = enc
	}
	warnings, err := credentials.CheckValue(name, value)
	if err != nil {
		s.writeError(w, r, invalid("the secret %s was not stored: %s", name, err.Error()))
		return
	}
	sc, err := s.secretScope(r, scope, true)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if e := s.refuseHelperSecret(sc, name); e != nil {
		s.writeError(w, r, e)
		return
	}
	if dryRun {
		s.writeSecret(w, sc, name, nil, warnings...)
		return
	}
	if err := s.opts.Secrets.Set(sc, name, value); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("secret set", "scope", sc, "name", name, "store", s.opts.Secrets.Backend(), "warnings", len(warnings))
	s.writeSecret(w, sc, name, s.pushCredential(r.Context(), sandbox.CredentialChange{Scope: sc, Name: name}), warnings...)
}

// checkSecret answers a PUT with dry_run and no value: it checks the scope,
// the name and the definition, and changes nothing.
func (s *server) checkSecret(w http.ResponseWriter, r *http.Request, scope, name string, spec *api.CustomSecretSpec) {
	if spec != nil {
		def, had, err := s.customDef(r, scope, name, *spec, false)
		if err == nil {
			err = customConflict(s.opts.CustomSecrets.List(), def, had)
		}
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, apiCustom(def))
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
	if e := s.refuseHelperSecret(sc, name); e != nil {
		s.writeError(w, r, e)
		return
	}
	if custom {
		if e := s.refuseNoDefinition(r.Context(), sc, name); e != nil {
			s.writeError(w, r, e)
			return
		}
	}
	s.writeSecret(w, sc, name, nil)
}

// refuseNoDefinition returns the answer for the value of a custom name that
// has no definition in the scope and that no kit credential uses, or nil.
func (s *server) refuseNoDefinition(ctx context.Context, scope, name string) *apiError {
	if e := refuseAccount(scope); e != nil {
		return e
	}
	if _, ok := s.opts.CustomSecrets.Get(scope, name); ok || s.kitCredentialUses(ctx, scope, name) {
		return nil
	}
	return invalid("%s is not a built-in credential service, and the scope %s has no custom secret with this name and no kit credential that uses it", name, scope).
		withHint(setCustomHint(scope, name))
}

// pushCredential gives a changed secret to the running sandboxes that use it
// (sandbox.Manager.PushCredential). It waits for them for pushTimeout. The
// caller must not hold customMu, because the wait can be long.
func (s *server) pushCredential(ctx context.Context, c sandbox.CredentialChange) []sandbox.CredentialSandbox {
	if s.mgr == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	return s.mgr.PushCredential(ctx, c)
}

// writeSecret answers with the entry of the secret name in scope. sandboxes
// are the running sandboxes that use it.
func (s *server) writeSecret(w http.ResponseWriter, scope, name string, sandboxes []sandbox.CredentialSandbox, warnings ...string) {
	entry := secrets.Entry{Scope: scope, Name: name}
	if list, err := s.opts.Secrets.List(); err == nil {
		if i := slices.IndexFunc(list, func(e secrets.Entry) bool { return e.Scope == scope && e.Name == name }); i >= 0 {
			entry = list[i]
		}
	}
	out := s.apiSecret(entry)
	if entry.Helper != "" {
		out = s.helperSecret(entry)
	}
	if len(warnings) > 0 {
		out.Warnings = &warnings
	}
	out.Sandboxes = apiCredentialSandboxes(sandboxes)
	writeJSON(w, http.StatusOK, out)
}

// kitCredentialFinder is the part of the sandbox manager that tells
// whether a kit credential uses a secret name. *sandbox.Manager
// implements it.
type kitCredentialFinder interface {
	KitCredentialUses(ctx context.Context, scope, name string) bool
}

var _ kitCredentialFinder = (*sandbox.Manager)(nil)

// kitCredentialUses tells whether a kit credential of the scope uses the
// secret name (sandbox.Manager.KitCredentialUses).
func (s *server) kitCredentialUses(ctx context.Context, scope, name string) bool {
	if s.mgr == nil {
		return false
	}
	f, ok := s.mgr.(kitCredentialFinder)
	return ok && f.KitCredentialUses(ctx, scope, name)
}

// setCustomHint is the hint for a custom secret with no definition.
func setCustomHint(scope, name string) string {
	hint := "Define the custom secret with: sandpit secret set-custom " + name + " --host HOST" + scopeFlag(scope) + ". List the built-in services with: sandpit services"
	if near := credentials.NearService(name); near != "" {
		hint = "Did you mean the service " + near + "? " + hint
	}
	return hint
}

// putCustomValue changes the value of a custom secret whose definition
// exists. The definition does not change. A name with no definition that a
// kit credential uses gets a kit-only secret: the value has no definition,
// so it goes to no host and to no guest variable. Only the kit credential
// sends it.
func (s *server) putCustomValue(w http.ResponseWriter, r *http.Request, scope, name string, value []byte) {
	sc, err := s.secretScope(r, scope, true)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if e := s.refuseHelperSecret(sc, name); e != nil {
		s.writeError(w, r, e)
		return
	}
	kitOnly, err := s.setCustomValue(r.Context(), sc, name, value)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if kitOnly {
		s.log.Info("kit secret value set", "scope", sc, "name", name, "store", s.opts.Secrets.Backend())
		s.writeSecret(w, sc, name, nil)
		return
	}
	s.log.Info("custom secret value set", "scope", sc, "name", name, "store", s.opts.Secrets.Backend())
	s.writeSecret(w, sc, name, s.pushCredential(r.Context(), sandbox.CredentialChange{Scope: sc, Name: name, Custom: true}))
}

// setCustomValue is the change of putCustomValue. kitOnly is true for a
// kit-only secret.
func (s *server) setCustomValue(ctx context.Context, scope, name string, value []byte) (kitOnly bool, err error) {
	s.customMu.Lock()
	defer s.customMu.Unlock()
	if e := s.refuseNoDefinition(ctx, scope, name); e != nil {
		return false, e
	}
	_, defined := s.opts.CustomSecrets.Get(scope, name)
	kitOnly = !defined
	if err := credentials.ValidateCustomValue(value); err != nil {
		return false, invalid("%s", err.Error())
	}
	return kitOnly, s.opts.Secrets.Set(scope, name, value)
}

// customDef checks the definition of a custom secret in a PUT, and returns
// it in its normal form. had tells that the scope has a definition with this
// name. With keep, the fields that spec does not have are those of this
// definition, and the secret can get its value from a helper.
func (s *server) customDef(r *http.Request, scope, name string, spec api.CustomSecretSpec, keep bool) (def credentials.Custom, had bool, err error) {
	none := credentials.Custom{}
	if _, ok := credentials.LookupService(name); ok {
		return none, false, invalid("%s is a built-in credential service, so it cannot be a custom secret", name).
			withHint("Set the secret of the service with: sandpit secret set " + name)
	}
	if !secrets.ValidName(name) {
		return none, false, invalid("the name of a custom secret must have 1 to 128 letters, digits, '.', '_' and '-', and start with a letter or a digit")
	}
	if s.opts.CustomSecrets == nil {
		return none, false, unavailable("custom secrets are not available: the daemon has no store for their definitions")
	}
	sc, err := s.secretScope(r, scope, true)
	if err != nil {
		return none, false, err
	}
	if e := refuseAccount(sc); e != nil {
		return none, false, e
	}
	old, had := s.opts.CustomSecrets.Get(sc, name)
	switch e := s.refuseHelperSecret(sc, name); {
	case keep && !had:
		return none, false, notFound("the scope %s has no custom secret %s, so there is no value to keep", sc, name).
			withHint("Define it with a value: run the command with no --keep-value.")
	case !keep && e != nil:
		return none, false, e
	}
	prefix := credentials.DefaultCustomPrefix
	if spec.Prefix != nil {
		prefix = *spec.Prefix
	}
	hosts := deref(spec.Hosts)
	if h := deref(spec.Host); h != "" {
		hosts = append([]string{h}, hosts...)
	}
	var places []string
	for _, p := range deref(spec.Places) {
		places = append(places, string(p))
	}
	if spec.Places != nil && len(places) == 0 {
		return none, false, invalid("places must have at least one of header, query and body")
	}
	env := deref(spec.Env)
	if keep {
		if len(hosts) == 0 {
			hosts = old.Hosts
		}
		if spec.Places == nil {
			places = old.Places
		}
		if spec.Env == nil {
			env = old.Env
		}
		if spec.Prefix == nil {
			prefix = old.Prefix
		}
	}
	def, err = credentials.ValidateCustom(credentials.Custom{Scope: sc, Name: name, Hosts: hosts, Places: places, Env: env, Prefix: prefix})
	if err != nil {
		return none, false, invalid("%s", err.Error())
	}
	return def, had, nil
}

// putCustomSecret makes or replaces the definition of a custom secret, and
// sets its value. With a nil value, it keeps the value that the secret has.
//
// When the hosts change, the old definition goes first. Then the old value
// never goes to a new host, and the new value never goes to an old host,
// while the value and the definition change one after the other.
func (s *server) putCustomSecret(w http.ResponseWriter, r *http.Request, scope, name string, value []byte, spec api.CustomSecretSpec) {
	def, _, err := s.customDef(r, scope, name, spec, value == nil)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if value != nil {
		if err := credentials.ValidateCustomValue(value); err != nil {
			s.writeError(w, r, invalid("%s", err.Error()))
			return
		}
	}
	sc := def.Scope
	old, saved, err := s.setCustomSecret(def, value)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("custom secret set", "scope", sc, "name", name, "hosts", saved.Hosts, "places", saved.Places, "env", saved.Env, "keep_value", value == nil, "store", s.opts.Secrets.Backend())
	var warnings []string
	if lost := slices.DeleteFunc(slices.Clone(old.Places), func(p string) bool { return slices.Contains(saved.Places, p) }); len(lost) > 0 {
		warnings = append(warnings, fmt.Sprintf("The gateway no longer writes the value in the %s of a request. If the service needs it there, add --in %s.",
			strings.Join(lost, " and the "), strings.Join(append(slices.Clone(saved.Places), lost...), ",")))
	}
	s.writeSecret(w, sc, name, s.pushCredential(r.Context(), sandbox.CredentialChange{Scope: sc, Name: name, Custom: true, OldVars: old.Env}), warnings...)
}

// setCustomSecret is the change of putCustomSecret. It returns the old
// definition, which is empty for a new custom secret, and the new one.
func (s *server) setCustomSecret(def credentials.Custom, value []byte) (old, saved credentials.Custom, err error) {
	store := s.opts.CustomSecrets
	s.customMu.Lock()
	defer s.customMu.Unlock()
	old, had := store.Get(def.Scope, def.Name)
	if err := customConflict(store.List(), def, had); err != nil {
		return old, saved, err
	}
	moved := had && value != nil && !slices.Equal(old.Hosts, def.Hosts)
	if moved {
		if _, err := store.Delete(def.Scope, def.Name); err != nil {
			return old, saved, err
		}
	}
	if value != nil {
		if err := s.opts.Secrets.Set(def.Scope, def.Name, value); err != nil {
			if moved {
				if _, perr := store.Put(old); perr != nil {
					s.log.Warn("cannot restore the definition of a custom secret", "scope", def.Scope, "name", def.Name, "err", perr)
				}
			}
			return old, saved, err
		}
	}
	saved, err = store.Put(def)
	return old, saved, err
}

// customConflict checks a new definition against the definitions that
// exist, before anything changes: the guest variables of the scope and the
// largest number of definitions.
func customConflict(list []credentials.Custom, def credentials.Custom, replace bool) error {
	if !replace && len(list) >= credentials.MaxCustomSecrets {
		return conflict("there are already %d custom secrets, which is the limit", credentials.MaxCustomSecrets).
			withHint("Remove a custom secret with: sandpit secret rm NAME")
	}
	for _, o := range list {
		if o.Scope != def.Scope || o.Name == def.Name {
			continue
		}
		for _, e := range def.Env {
			if slices.Contains(o.Env, e) {
				return invalid("the guest variable %s is already a variable of the custom secret %s in the scope %s", e, o.Name, def.Scope).
					withHint("Give another variable with --env, or remove the other custom secret.")
			}
		}
	}
	return nil
}

func (s *server) DeleteSecret(w http.ResponseWriter, r *http.Request, scope string, name string) {
	sc, err := s.secretScope(r, scope, false)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if !secrets.ValidName(name) {
		s.writeError(w, r, invalid("the secret name is not valid"))
		return
	}
	// The definition goes first, so that the binding is not active while
	// the value goes.
	s.customMu.Lock()
	old, _ := s.opts.CustomSecrets.Get(sc, name)
	removed, err := s.opts.CustomSecrets.Delete(sc, name)
	if err != nil {
		s.customMu.Unlock()
		s.writeError(w, r, err)
		return
	}
	// A helper secret is never an OAuth record. Its removal does not read
	// the value, so that no credential helper runs.
	if svc, ok := credentials.LookupService(name); ok && svc.OAuth != "" && s.logins != nil && !s.isHelperSecret(sc, name) {
		// A built-in service has no custom definition, so the changes of
		// the custom secrets do not wait for the revoke, which can take
		// 15 seconds. The OAuth manager takes the lock of the record, so
		// that a refresh does not write it again, and revokes an OAuth
		// record at the provider.
		s.customMu.Unlock()
		err = s.logins.RemoveRecord(r.Context(), sc, name)
	} else {
		err = s.opts.Secrets.Delete(sc, name)
		s.customMu.Unlock()
	}
	if err != nil && !(removed && errors.Is(err, secrets.ErrNotFound)) {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("secret removed", "scope", sc, "name", name, "custom", removed)
	// The new sessions of the running sandboxes lose the variables. A kit
	// secret has none.
	if _, ok := credentials.LookupService(name); ok || removed {
		s.pushCredential(r.Context(), sandbox.CredentialChange{Scope: sc, Name: name, Custom: !ok, OldVars: old.Env})
	}
	w.WriteHeader(http.StatusNoContent)
}

// injectionText describes the injection rules of a service.
func injectionText(svc credentials.Service) string {
	var kinds []string
	for _, in := range svc.Inject {
		if in.Kind != "" && !slices.Contains(kinds, in.Kind) {
			kinds = append(kinds, in.Kind)
		}
	}
	return strings.Join(kinds, ",")
}

// ListServices implements api.ServerInterface. A service with an OAuth
// provider lists its login methods when the daemon can run OAuth logins.
func (s *server) ListServices(w http.ResponseWriter, _ *http.Request) {
	svcs := credentials.Services()
	out := make([]api.Service, 0, len(svcs))
	for _, svc := range svcs {
		a := api.Service{
			Name:      svc.Name,
			Env:       nonNil(append([]string(nil), svc.EnvVars...)),
			Hosts:     nonNil(append([]string(nil), svc.Hosts...)),
			Injection: ptrIf(injectionText(svc)),
			Available: ptr(svc.Available()),
		}
		if s.logins != nil && svc.Available() {
			a.LoginMethods = apiLoginMethods(svc)
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, out)
}
