// Package credentials connects secrets to hosts, makes the placeholders that
// the guest sees, and changes proxied HTTP requests and responses.
//
// A binding connects a secret to host patterns and to injection rules, for
// example "write x-api-key for api.anthropic.com". At start, the guest gets a
// placeholder for each binding, for example
// ANTHROPIC_API_KEY=sk-ant-sandpit-<random>. Each sandbox gets different
// random placeholders.
//
// For a request to a bound host, the proxy decrypts TLS, removes the auth
// header that the binding owns, and writes the real value. The proxy removes
// secret values from responses. If a placeholder or a real value goes to a
// host outside its binding, the proxy blocks the request.
//
// The proxy reads bindings and secrets at request time, so a new secret value
// has an effect at once.
package credentials

import (
	"io"
	"net/http"

	"github.com/itbm/sandpit/internal/secrets"
)

// Injection kinds.
const (
	// InjectHeader writes Header: <value>.
	InjectHeader = "header"
	// InjectBearer writes Authorization: Bearer <value>.
	InjectBearer = "bearer"
	// InjectBasicPassword writes Authorization: Basic base64(<user>:<value>).
	InjectBasicPassword = "basic-password"
	// InjectAnthropic writes x-api-key for an API key, or Authorization:
	// Bearer for an OAuth token (a value that starts with "sk-ant-oat").
	InjectAnthropic = "anthropic"
	// InjectSigV4 signs the request again with AWS SigV4 (phase 2).
	InjectSigV4 = "sigv4"
)

// InjectRule tells how to write a secret for some hosts.
type InjectRule struct {
	// Hosts are host patterns (policy.ParsePattern syntax). Empty means all
	// hosts of the service.
	Hosts []string `json:"hosts,omitempty"`
	Kind  string   `json:"kind"`
	// Header is the header name for InjectHeader.
	Header string `json:"header,omitempty"`
	// BasicUser is the user name for InjectBasicPassword.
	BasicUser string `json:"basic_user,omitempty"`
	// QueryParam, when set, also replaces the placeholder in this URL query
	// parameter, for example "key" for Google.
	QueryParam string `json:"query_param,omitempty"`
}

// Service is a built-in credential service.
type Service struct {
	Name string `json:"name"`
	// EnvVars get the placeholder in the guest.
	EnvVars []string `json:"env"`
	// Hosts are the bound host patterns.
	Hosts []string `json:"hosts"`
	// Inject are the injection rules. The first rule that matches the host
	// applies.
	Inject []InjectRule `json:"inject"`
	// OwnedHeaders are removed from each request to a bound host before the
	// proxy writes the real value.
	OwnedHeaders []string `json:"owned_headers"`
	// PlaceholderFormat is a fmt format with one %s for 32 random
	// characters, for example "sk-ant-sandpit-%s".
	PlaceholderFormat string `json:"placeholder_format"`
	// Phase is the roadmap phase that supports the service.
	Phase int `json:"phase"`

	// available is true when this version of Sandpit supports the service.
	// Only the built-in table sets it.
	available bool
}

// Available tells if this version of Sandpit supports the service. Only an
// available service gets bindings, guest variables and injection. Phase
// tells when a service that is not available comes. A Service that a
// caller makes is not available.
func (s Service) Available() bool { return s.available }

// Services returns the built-in services, sorted by name. Phase 1 has
// anthropic, openai, google, github, mistral, groq, xai and openrouter. The
// list also has the services that are not available yet, for example aws
// (phase 2). See Service.Available.
func Services() []Service { return services() }

// LookupService returns a built-in service.
func LookupService(name string) (Service, bool) { return lookupService(name) }

// NewPlaceholder returns a placeholder in the format, with 32 random
// characters from [A-Za-z0-9] made with crypto/rand.
func NewPlaceholder(format string) string { return newPlaceholder(format) }

// Binding connects a secret to a sandbox.
type Binding struct {
	// Service is the service name.
	Service string `json:"service"`
	// Placeholder is the value that the guest sees.
	Placeholder string `json:"placeholder"`
}

// Sandbox is the credential state of one sandbox. The sandbox manager makes
// it at create time and keeps it in the sandbox state file, so the
// placeholders stay the same after a restart.
type Sandbox struct {
	// Name is the sandbox name, the secret scope of the sandbox.
	Name     string    `json:"name"`
	Bindings []Binding `json:"bindings"`
}

// NewSandbox makes bindings with new placeholders for each service.
// Unknown service names are an error. A service that is not available is
// also an error.
func NewSandbox(name string, services []string) (*Sandbox, error) { return newSandbox(name, services) }

// Env returns the guest variables for the bindings whose secret exists in
// the store (sandbox scope first, then global).
func (s *Sandbox) Env(store secrets.Store) map[string]string { return s.env(store) }

// Services returns the service names that have a secret in the store.
func (s *Sandbox) Services(store secrets.Store) []string { return s.servicesWithSecret(store) }

// Misuse describes a blocked request.
type Misuse struct {
	Service string `json:"service"`
	// Host is the host of the request, with each placeholder and real
	// value replaced by Redacted: a value can be in the host name.
	Host string `json:"host"`
	// Where is "header", "query", "body" or "url".
	Where string `json:"where"`
	// Real is true when a real value (not a placeholder) was found.
	Real bool `json:"real"`
}

// Injector changes requests and responses. It is safe for concurrent use.
type Injector struct{ store secrets.Store }

// NewInjector returns an injector that reads values from store.
func NewInjector(store secrets.Store) *Injector { return &Injector{store: store} }

// Bound tells if host has a binding with a secret in the sandbox. The proxy
// decrypts TLS for bound hosts.
func (i *Injector) Bound(sb *Sandbox, host string) bool { return i.bound(sb, host) }

// Prepare changes an outbound request to host, before the proxy sends it.
//
// For each binding of host: it removes the owned headers and writes the
// real value, and replaces the placeholder in the query parameter of the
// rule. For other bindings: if their placeholder or real value is in the
// URL or a header, it returns a Misuse and the proxy must block the request.
// It also wraps r.Body so that a placeholder or a real value of a binding
// that does not own host makes the body read fail with an error that wraps
// ErrMisuse. Plain HTTP requests (not TLS) never get real values: call
// Prepare with tls=false to check misuse only.
func (i *Injector) Prepare(r *http.Request, sb *Sandbox, host string, tls bool) (*Misuse, error) {
	return i.prepare(r, sb, host, tls)
}

// ScrubResponse removes the real values of all bindings of the sandbox from
// the response headers and body. It replaces each value with its
// placeholder. The body is changed as a stream. It reads the values again:
// for a proxied request, use the Values of the request (see Load). When the
// store fails, the values are not known, and the response becomes an error
// response with no header and no body of the server.
func (i *Injector) ScrubResponse(resp *http.Response, sb *Sandbox) { i.scrubResponse(resp, sb) }

// Load reads the secret values of the bindings of the sandbox, for one
// proxied request. The proxy uses the same Values for the request
// (Prepare), its response (ScrubResponse) and its records (Redact). So the
// response is scrubbed of the values that the request got, also when the
// store fails or a value changes in between. On a store error, Load
// returns the error and Values that know no value: their Prepare returns
// the error, their ScrubResponse replaces the response with an error, and
// their Redact replaces all text.
func (i *Injector) Load(sb *Sandbox) (*Values, error) { return i.values(sb) }

// Redact replaces each placeholder and each real value of the bindings of
// the sandbox in s with Redacted. It reads the values; see Values.Redact.
func (i *Injector) Redact(sb *Sandbox, s string) string { return i.redact(sb, s) }

// Values are the secret values of the bindings of one sandbox, read once
// with Load. They are safe for concurrent use. A nil *Values knows no
// binding.
type Values struct {
	vals []value
	// err is the store error, when the values are not known.
	err error
}

// Prepare is Injector.Prepare with these values.
func (v *Values) Prepare(r *http.Request, host string, tls bool) (*Misuse, error) {
	return v.prepare(r, host, tls)
}

// ScrubResponse is Injector.ScrubResponse with these values. Call it also
// for the header of each 1xx answer.
func (v *Values) ScrubResponse(resp *http.Response) { v.scrubResponse(resp) }

// Redact replaces each placeholder and each real value in s with Redacted,
// for logs, events and audit records. It finds the forms that the misuse
// check of Prepare finds: the exact value, the value in another case, and
// a percent-escaped value. When a value is in a form that cannot be cut out
// of s, or when the values are not known, it returns Redacted.
func (v *Values) Redact(s string) string { return v.redact(s) }

// ErrMisuse is wrapped by the body read error when a body carries a secret
// to a host outside its binding.
var ErrMisuse = errMisuse

// NewReplacer returns a reader that replaces each old string with its new
// string in a stream. It keeps only len(longest old)-1 bytes back. The
// proxy uses it for bodies.
func NewReplacer(r io.Reader, pairs map[string]string) io.Reader { return newReplacer(r, pairs) }
