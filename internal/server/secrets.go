package server

import (
	"net/http"
	"slices"
	"strings"

	"github.com/itbm/sandpit/internal/credentials"
	"github.com/itbm/sandpit/internal/secrets"
	"github.com/itbm/sandpit/pkg/api"
)

// Secret kinds of the API model.
const (
	secretKindService = "service"
	secretKindCustom  = "custom"
)

func (s *server) apiSecret(e secrets.Entry) api.Secret {
	out := api.Secret{Scope: e.Scope, Name: e.Name, Kind: secretKindCustom, Store: ptrIf(s.opts.Secrets.Backend())}
	if svc, ok := credentials.LookupService(e.Name); ok {
		out.Kind = secretKindService
		out.Hosts = slicePtr(svc.Hosts)
	}
	if !e.UpdatedAt.IsZero() {
		t := e.UpdatedAt
		out.UpdatedAt = &t
	}
	return out
}

func (s *server) ListSecrets(w http.ResponseWriter, r *http.Request) {
	list, err := s.opts.Secrets.List()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := make([]api.Secret, 0, len(list))
	for _, e := range list {
		if e.Scope == secrets.ScopeSystem {
			continue
		}
		out = append(out, s.apiSecret(e))
	}
	writeJSON(w, http.StatusOK, out)
}

// secretScope checks the scope of a secret: "global" or a sandbox. It
// returns the sandbox name for a sandbox ID. With mustExist, the sandbox
// must exist; else an unknown scope name is kept, so that secrets of a
// removed sandbox can be removed.
func (s *server) secretScope(r *http.Request, scope string, mustExist bool) (string, error) {
	switch {
	case scope == secrets.ScopeGlobal:
		return scope, nil
	case scope == secrets.ScopeSystem:
		return "", invalid("the system scope holds daemon secrets; use global or a sandbox name")
	case !secrets.ValidName(scope):
		return "", invalid("the scope must be global or a sandbox name")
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

// secretName checks the name of a new secret: an available service.
func secretName(name string) error {
	svc, ok := credentials.LookupService(name)
	switch {
	case ok && !svc.Available():
		return phaseError("The "+name+" credential service", svc.Phase)
	case ok:
		return nil
	case !secrets.ValidName(name):
		return invalid("the secret name must be a credential service, for example anthropic").
			withHint("List the services with: sandpit services")
	}
	return phaseError("Custom secrets for one host", 2).
		withHint("Use the name of a built-in service. List the services with: sandpit services")
}

func (s *server) PutSecret(w http.ResponseWriter, r *http.Request, scope string, name string) {
	var body struct {
		Value *string `json:"value"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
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
	if err := secretName(name); err != nil {
		s.writeError(w, r, err)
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
	sc, err := s.secretScope(r, scope, true)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if err := s.opts.Secrets.Set(sc, name, value); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("secret set", "scope", sc, "name", name, "store", s.opts.Secrets.Backend())
	entry := secrets.Entry{Scope: sc, Name: name}
	if list, err := s.opts.Secrets.List(); err == nil {
		if i := slices.IndexFunc(list, func(e secrets.Entry) bool { return e.Scope == sc && e.Name == name }); i >= 0 {
			entry = list[i]
		}
	}
	writeJSON(w, http.StatusOK, s.apiSecret(entry))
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
	if err := s.opts.Secrets.Delete(sc, name); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("secret removed", "scope", sc, "name", name)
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

func (s *server) ListServices(w http.ResponseWriter, _ *http.Request) {
	svcs := credentials.Services()
	out := make([]api.Service, 0, len(svcs))
	for _, svc := range svcs {
		out = append(out, api.Service{
			Name:      svc.Name,
			Env:       nonNil(append([]string(nil), svc.EnvVars...)),
			Hosts:     nonNil(append([]string(nil), svc.Hosts...)),
			Injection: ptrIf(injectionText(svc)),
			Phase:     svc.Phase,
			Available: ptr(svc.Available()),
		})
	}
	writeJSON(w, http.StatusOK, out)
}
