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
//
// Each built-in service has an availability flag (Service.Available). An
// unavailable service gets no binding, no guest variable, no TLS decryption
// and no injection. Its placeholder still counts as a value that must not
// leave the sandbox.
//
// Two built-in services can bind the same host, for example github and
// copilot on api.github.com. Then only one binding writes its value: the
// first binding whose placeholder is in one of its owned headers or in the
// query parameter of its rule, else the first binding with a secret. A
// binding that the guest selects with its placeholder never gets the secret
// of the other binding.
//
// The aws service is different. Its value is an AWS key in the
// credential_process format (see ParseAWSSecret), and the guest gets one
// placeholder for the access key ID and one for the secret key. The proxy
// signs each request to a Bedrock runtime host again with AWS Signature
// Version 4 and the real key. It reads the whole request body to sign it.
// The limits are 32 MiB for one body and 128 MiB for the bodies that one
// sandbox has in the proxy at the same time. A larger body gets HTTP 413.
//
// The cursor service has an exchange endpoint: the agent sends its API key
// one time, and gets session tokens. The guest gets placeholders for these
// tokens also (see SessionExchange).
//
// The services anthropic, openai and google also take an OAuth record
// (ValueOAuth) in place of an API key: the tokens of an agent login, which
// the daemon keeps on the host (see package oauth). The guest never gets a
// real token and gets no API key variable for such a record. The daemon
// gives the agent placeholder tokens in its credential files instead. The
// proxy writes "Authorization: Bearer" with the real access token for each
// request to an API host of the provider, and it refreshes the record on
// the host shortly before the access token expires (OAuthHooks). Each
// placeholder that the sandbox got for the login, also of an earlier
// generation, is a value that must not leave the sandbox. A binding of
// such a service makes the API and token hosts of the provider bound even
// with no secret, so that the gateway decrypts the first login of an
// agent.
//
// A custom secret is a secret of the user for one or more hosts. Its
// definition (Custom) gives the hosts, the places in a request, the guest
// variables and the start of the placeholder. A CustomStore keeps the
// definitions in a file with no values; the values stay in the secret store.
// EnsureCustom gives a sandbox a binding for each custom secret of the
// global scope and of the sandbox scope. For a TLS request to one of the
// hosts, the proxy replaces the placeholder with the value in the places of
// the definition: the header values, the query and the body (injection kind
// InjectReplace). It does not change the path, the trailers or a compressed
// body. The placeholder or the value in a request to another host is a
// misuse, and the proxy blocks the request.
package credentials

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/secrets"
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
	// For an OAuth record (ValueOAuth), it writes Authorization: Bearer
	// with the access token, and adds the anthropic-beta value
	// oauth.AnthropicBeta when the request has no known access
	// placeholder.
	InjectAnthropic = "anthropic"
	// InjectSigV4 signs the request again with AWS Signature Version 4,
	// with a value in the format ValueAWS. The signer runs after all other
	// changes of the request, because the signature covers the body.
	InjectSigV4 = "sigv4"
	// InjectReplace replaces the placeholder with the real value in the
	// header values, in the query and in the body. Custom secrets use it.
	// In a Basic auth value, it replaces the placeholder in the decoded
	// credentials. In the body, it escapes the value for JSON
	// (application/json and each +json type) and for forms
	// (application/x-www-form-urlencoded), and writes it raw for all other
	// types. It does not change the path, the trailers or a body with a
	// content coding.
	InjectReplace = "replace"
	// InjectSession writes Authorization: Bearer <value> only for the
	// exchange endpoint of the service (Service.Session). The endpoint
	// gives session tokens for the value. For the other requests, it
	// changes the placeholder of a session token to the token. See
	// SessionExchange.
	InjectSession = "session"
)

// Value formats of a service (Service.ValueFormat).
const (
	// ValueText is a value of one text, for example an API key.
	ValueText = ""
	// ValueAWS is an AWS key in the credential_process JSON format (see
	// ParseAWSSecret). The proxy finds, scrubs and redacts each part of
	// the key: the access key ID, the secret key and the session token.
	ValueAWS = "aws"
	// ValueOAuth is an OAuth record in the stored form of oauth.Token.
	// It is never the ValueFormat of a service: a service with an OAuth
	// provider (Service.OAuth) keeps an OAuth record or an API key, and
	// ValueFormatOf tells which one a value is. The proxy finds, scrubs
	// and redacts the access token, the refresh token and the ID token of
	// the record.
	ValueOAuth = "oauth"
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
	// Format is the header value for InjectFormat, with one %s for the
	// value, for example "Bearer %s". "%%" is a literal percent sign.
	Format string `json:"format,omitempty"`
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
	// VarFormats give a guest variable its own placeholder, in a format
	// such as PlaceholderFormat. The binding keeps these placeholders in
	// Binding.Vars. A variable with no format here gets the placeholder of
	// the binding. For aws, AWS_ACCESS_KEY_ID gets "AKIASANDPIT%s" and
	// AWS_SECRET_ACCESS_KEY gets "sandpit-aws-%s".
	VarFormats map[string]string `json:"var_formats,omitempty"`
	// ValueFormat is the format of the secret value: ValueText or
	// ValueAWS.
	ValueFormat string `json:"value_format,omitempty"`
	// OAuth is the name of the OAuth provider of the service (package
	// oauth), or empty. A service with a provider can keep an OAuth
	// record (ValueOAuth) in place of an API key. The API hosts and the
	// token hosts of the provider are then the hosts of the value.
	OAuth string `json:"oauth,omitempty"`
	// Session is the exchange endpoint of a service with the injection
	// kind InjectSession, or nil.
	Session *SessionExchange `json:"session,omitempty"`

	// available is true when this version of Sandpit supports the service.
	// Only the built-in table sets it.
	available bool
	// kitOAuth is the oauth form of a kit credential, or nil. Only
	// ServiceFromKit sets it.
	kitOAuth *kitOAuth
}

// Available tells if this version of Sandpit supports the service. Only an
// available service gets bindings, guest variables and injection. A
// Service that a caller makes is not available.
func (s Service) Available() bool { return s.available }

// Services returns the built-in services, sorted by name. The list can also
// have services that this version of Sandpit does not support. See
// Service.Available.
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
	// Placeholder is the value that the guest sees. When the first
	// variable of the service has a placeholder in Vars, Placeholder is
	// that placeholder.
	Placeholder string `json:"placeholder"`
	// Vars are the placeholders of the guest variables that have their own
	// format (Service.VarFormats), by variable name. The other variables
	// get Placeholder. A binding never changes its map after it is made:
	// copies of a Sandbox share the maps.
	Vars map[string]string `json:"vars,omitempty"`
	// Custom is true for the binding of a custom secret. Service is then
	// the name of the custom secret, and the definition comes from a
	// CustomLookup at request time. The binding has no Vars: all guest
	// variables of the custom secret get Placeholder.
	Custom bool `json:"custom,omitempty"`
	// KeyOnly is true when the agent of the sandbox can use only an API
	// key of the service, and not the OAuth login of the service (see
	// SetKeyOnly).
	KeyOnly bool `json:"key_only,omitempty"`
	// Kit is set for the binding of a kit credential (see ServiceFromKit).
	// Service is then KitBindingName of the secret. Copies of a Sandbox
	// share the KitBinding, so that a phase change reaches each copy.
	Kit *KitBinding `json:"kit,omitempty"`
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
// the store (sandbox scope first, then global). A binding whose secret is
// an OAuth record (ValueOAuth) gives no variable.
func (s *Sandbox) Env(store secrets.Store) map[string]string { return s.env(store) }

// Services returns the service names that have a secret in the store.
func (s *Sandbox) Services(store secrets.Store) []string { return s.servicesWithSecret(store) }

// EnsureServices adds a binding with new placeholders for each service in
// services that the sandbox has no binding for. The sandbox manager calls
// it at start, so that a sandbox from an earlier version gets the services
// that its agent has now. It never changes a binding or a placeholder that
// exists. It ignores unknown services and services that are not
// available. It returns true when it added a binding. Bindings are not
// safe for concurrent changes: the caller holds the lock of the sandbox,
// or changes a copy.
func (s *Sandbox) EnsureServices(services []string) bool { return s.ensureServices(services) }

// SetKeyOnly sets KeyOnly of each binding: true for the services in
// services, and false for the others. The binding of such a service uses
// only an API key. The gateway does not give the OAuth login of the
// service to the sandbox, and it does not change a request to the login
// hosts of the OAuth provider. So a login that the agent makes itself in
// the sandbox does not get the token of another account. It returns true
// when it changed a binding. The rules of EnsureServices for concurrent
// changes apply.
func (s *Sandbox) SetKeyOnly(services []string) bool { return s.setKeyOnly(services) }

// EnsureCustom adds a binding with a new placeholder for each custom
// secret of the global scope and of the sandbox scope that the sandbox has
// no binding for. A definition of the sandbox scope wins over a
// definition of the global scope with the same name. The sandbox manager
// calls it at create and at start, before it builds the guest variables.
// It keeps the placeholder of a binding that exists. When the prefix of
// the definition changed, the binding gets a new placeholder with the new
// prefix. It never removes a binding. It returns true when it added or
// changed a binding. Bindings are not safe for concurrent
// changes: the caller holds the lock of the sandbox, or changes a copy.
func (s *Sandbox) EnsureCustom(custom CustomLookup) bool { return s.ensureCustom(custom) }

// EnvWith returns the guest variables of Env, and the guest variables of
// each custom secret binding whose definition is in custom and whose
// value exists in the store. A custom secret variable wins over a service
// variable with the same name, and a variable of the sandbox scope wins
// over the same variable of the global scope.
func (s *Sandbox) EnvWith(store secrets.Store, custom CustomLookup) map[string]string {
	return s.envWith(store, custom)
}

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
	// Custom is true when Service is the name of a custom secret.
	Custom bool `json:"custom,omitempty"`
	// SameProvider is true when a placeholder of a built-in service went
	// to another host of its own provider in the URL or a header, for
	// example the placeholder of an OpenAI API key to chatgpt.com. An
	// agent does this with no bad intent, so it is a normal deny and not
	// a security alert. The proxy blocks the request in both cases. It is
	// never true for a real value or for a value in the body.
	SameProvider bool `json:"same_provider,omitempty"`
}

// Injector changes requests and responses. It is safe for concurrent use.
type Injector struct {
	store secrets.Store
	// custom gives the definitions of the custom secrets. With nil, the
	// custom bindings of a sandbox are not active.
	custom CustomLookup
	// budget counts the request bodies that the SigV4 signer holds in
	// memory for each sandbox.
	budget sigV4Budget
	// replace counts the request bodies that the custom replacement holds
	// in memory for each sandbox.
	replace sigV4Budget
	// oauth gives the OAuth placeholders and refreshes the records. It
	// can be nil.
	oauth OAuthHooks
	// providers are the OAuth providers by name. Nil means the built-in
	// providers.
	providers map[string]*oauthProvider
	// limits are the rate limits of the bindings. Nil means no limit.
	limits *RateLimiter
	// rejections keeps the secrets that a server refused, or is nil.
	rejections *Rejections
	// settings gives the settings in force, or is nil (see HostKeys).
	settings func() config.Settings
}

// NewInjector returns an injector that reads values from store. Its
// custom secret bindings are not active; see NewInjectorWith. It knows no
// OAuth placeholder and refreshes no OAuth record; see
// NewInjectorOptions.
func NewInjector(store secrets.Store) *Injector { return newInjector(store, nil) }

// NewInjectorWith returns an injector that reads values from store and the
// definitions of the custom secrets from custom. It reads both at request
// time, so a new host or a new value has an effect at once. The gateway
// and the server must use the same custom.
func NewInjectorWith(store secrets.Store, custom CustomLookup) *Injector {
	return newInjector(store, custom)
}

func newInjector(store secrets.Store, custom CustomLookup) *Injector {
	return &Injector{store: store, custom: custom, replace: sigV4Budget{limit: maxSandboxReplaceBody}}
}

// Bound tells if host has a binding with a secret in the sandbox. The proxy
// decrypts TLS for bound hosts. The API and token hosts of the OAuth
// provider of a service are bound for each binding of the service, also
// with no secret.
func (i *Injector) Bound(sb *Sandbox, host string) bool { return i.bound(sb, host) }

// Prepare changes an outbound request to host, before the proxy sends it.
//
// For each binding of host: it removes the owned headers and writes the
// real value, and replaces the placeholder in the query parameter of the
// rule. When more than one built-in service binds host, only one of them
// does this. It is the first binding whose placeholder is in an owned
// header or in the query parameter of its rule. When no placeholder is
// there, it is the first binding with a secret. A binding that the request
// selects by its placeholder never gets the secret of another binding.
// Then each custom secret binding of host replaces its placeholder in the
// header values, the query and the body (see InjectReplace). For this,
// Prepare reads a body of a known length of up to 1 MiB into
// memory, so that its ContentLength stays exact. It changes any other body
// as a stream, and the body can then get an unknown length (ContentLength
// -1). For other bindings: if their placeholder or real value is in the
// URL or a header, it returns a Misuse and the proxy must block the request.
// It also wraps r.Body so that a placeholder or a real value of a binding
// that does not own host makes the body read fail with an error that wraps
// ErrMisuse. Plain HTTP requests (not TLS) never get real values: call
// Prepare with tls=false to check misuse only.
//
// A binding with an OAuth record owns the API and token hosts of its
// provider. It writes "Authorization: Bearer" with the access token only
// for an API host (see InjectAnthropic), never for a token host or a
// blocked endpoint of the provider. A blocked endpoint gets no API key
// either, and loses the owned headers of the service, also when the
// binding has no secret. Each OAuth
// placeholder of the sandbox is a misuse outside these hosts. Prepare first refreshes an
// OAuth record that expires within OAuthRefreshMargin, as LoadContext
// does, with the context of r.
//
// A binding with the injection kind InjectSigV4 signs the request last.
// Prepare then reads the whole body through the misuse check, so a misuse
// in the body comes back as a Misuse. For a request that the signer
// refuses, for example a body that is too large, the error is a
// *RequestError with the HTTP status for the guest. The room that the body
// of a signed request takes in the body limit of the sandbox comes back
// when the context of r ends. When the context has no end, the room comes
// back when the body is closed. A refused request gives its room back at
// once.
//
// With rate limits (InjectorOptions.RateLimits), each binding whose value
// goes into the request takes one request from its limit before Prepare
// writes a value. Over the limit, Prepare writes no value and returns a
// *RateLimitError. The proxy must not send the request.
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
// their Redact replaces all text. Load never refreshes an OAuth record, so
// it never waits for an OAuth provider: the proxy also uses it for its
// records. For a proxied request, use LoadContext, which refreshes a record
// that expires soon.
func (i *Injector) Load(sb *Sandbox) (*Values, error) {
	return i.values(context.Background(), sb, false)
}

// Redact replaces each placeholder and each real value of the bindings of
// the sandbox in s with Redacted. It reads the values; see Values.Redact.
func (i *Injector) Redact(sb *Sandbox, s string) string { return i.redact(sb, s) }

// Values are the secret values of the bindings of one sandbox, read once
// with Load. A nil *Values knows no binding. Prepare, Answered,
// GitReadRetry and DropForGitRead are for the one request of the values.
// The other methods are safe for concurrent use.
type Values struct {
	vals []value
	// err is the store error, when the values are not known.
	err error
	// budget and sandbox give the body limit of the sandbox for the
	// SigV4 signer. A nil budget has no room for a body. replace is the
	// body limit of the custom replacement.
	budget  *sigV4Budget
	replace *sigV4Budget
	sandbox string
	// limits are the rate limits of the bindings, or nil.
	limits *RateLimiter
	// rejections gets the answers of the servers (Answered), or is nil.
	// loaded is the time at which the injector read the values.
	rejections *Rejections
	loaded     time.Time
	// used are the secrets that prepare wrote into the request.
	used []Use
	// inj is the injector of the values. guest is true for a request of a
	// guest, and ownRemoved tells that the request lost a credential of the
	// sandbox (see PrepareGuest).
	inj               *Injector
	guest, ownRemoved bool
	// session has the session tokens of the request (see session.go).
	session sessionState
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

// RequestError is an error of Prepare for a request that the proxy must
// refuse with an HTTP status, for example 413 for a request body that is
// too large to sign. The text never quotes the request or a secret, so the
// proxy can show it to the guest.
type RequestError struct {
	// StatusCode is the HTTP status of the answer to the guest.
	StatusCode int
	err        error
}

// Error returns the reason, with no request data and no secret.
func (e *RequestError) Error() string { return e.err.Error() }

// Unwrap returns the reason.
func (e *RequestError) Unwrap() error { return e.err }

// requestError returns a *RequestError for err.
func requestError(status int, err error) error {
	if err == nil {
		err = errors.New(http.StatusText(status))
	}
	return &RequestError{StatusCode: status, err: err}
}

// NewReplacer returns a reader that replaces each old string with its new
// string in a stream. It keeps only len(longest old)-1 bytes back. The
// proxy uses it for bodies.
func NewReplacer(r io.Reader, pairs map[string]string) io.Reader { return newReplacer(r, pairs) }
