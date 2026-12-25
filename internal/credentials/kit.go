package credentials

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"golang.org/x/net/http/httpguts"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Kit credentials.
//
// A kit asks for a credential with the capability type credential@1 of
// the Kit Specification. The request names a secret of the host secret
// store (its service) and, for an API key, a guest variable and inject
// rules. ServiceFromKit converts one request for one kit phase to a
// Service.
//
// A sandbox gets one binding for each credential service of its kits
// (Sandbox.EnsureKit). The Service of the binding is KitBindingName of
// the secret, for example "kit:acme-token". A secret name cannot have
// ":", so this name is never the name of a built-in service or of a
// custom secret. The binding has one placeholder (the sentinel of the Kit
// Specification) for the install phase and the runtime phase. So a value
// that an install hook writes into a file still works at run time.
//
// A kit binding is active only in a phase that its kits ask for:
// ActivateKit sets the definitions of the current phase, and
// DeactivateKit removes them. Copies of a Sandbox share the activation
// (Binding.Kit), so the proxy sees a phase change at once.
//
// An active kit binding works as a built-in service. For a TLS request
// to one of its hosts, the proxy removes the header of the inject rule of
// the host and writes the value: in the header (InjectHeader), in the
// header with a format (InjectFormat), or as the Basic auth password
// (InjectBasicPassword). It writes no other header, so a request to one
// host never loses the header of a rule of another host. The proxy
// removes the value from responses. The placeholder or the value in a
// request to another host is a misuse.
//
// An inactive kit binding owns no host. Its placeholder and its value are
// a misuse in each request. A binding is inactive in a phase that its
// kits do not ask for, after the sandbox stops, and when a new daemon
// loads the sandbox until the kit handler activates it again.
//
// In a sandbox with a kit binding, a custom secret binding with the name
// of the secret of the kit binding owns no host either: its placeholder
// and its value are a misuse in each request. So only the kit binding
// decides where and in which phase the value goes. A custom secret has
// no phase, and its placeholder replacement works in each part of a
// request, so it must not open a way around the phases of the kits.
//
// The value comes only from the secret store: the sandbox scope first,
// then the global scope, with the white space at the start and the end
// removed. A value with fewer than MinCustomValue bytes counts as
// missing, because the proxy cannot find a shorter value in requests and
// responses.
//
// A request can also have the oauth form of credential@1
// (oauth.KitProvider). The value is then an OAuth record (oauth.Token) in
// the secret store, also in the sandbox scope. An active binding with the
// oauth form owns the resource hosts (resourceHosts and the inject
// domains) and the host of the token endpoint. For a TLS request to a
// resource host, the proxy writes "Authorization: Bearer" and the real
// access token, as for the OAuth record of a built-in service. The guest
// sees only the sentinels of the kit: the proxy removes the real tokens
// from responses and puts the sentinels in their place. The gateway gives
// the requests to the token endpoint to package oauth
// (oauth.Proxy.KitRoundTrip). With no value, the binding still owns these
// hosts, so that the first login of the guest is not a misuse. The
// sentinels are fixed texts that the kit names, so they are not a misuse
// at other hosts. A text value of a binding with the oauth form works only
// at the inject domains of its apiKey.
//
// Env and EnvWith do not give the guest variable of a kit binding. The
// kit handler of the sandbox manager puts the placeholder into the
// environment of the hooks and of the workload in the phases that the
// kits ask for.

// KitPrefix starts the Service of the binding of a kit credential.
const KitPrefix = "kit:"

// The kit phases. They have the values of kits.PhaseInstall and
// kits.PhaseRuntime. This package does not import package kits.
const (
	kitPhaseInstall = "install"
	kitPhaseRuntime = "runtime"
)

// Limits of a kit credential.
const (
	// maxKitInject is the largest number of inject rules.
	maxKitInject = 64
	// maxKitDomain is the longest domain: a host name and a port.
	maxKitDomain = 253 + len(":65535")
	// maxKitHeader is the longest header name.
	maxKitHeader = 128
	// maxKitFormat is the longest format.
	maxKitFormat = 1024
	// maxKitUser is the longest Basic auth user name.
	maxKitUser = 256
	// maxKitEnvName is the longest guest variable name.
	maxKitEnvName = 128
	// maxKitText is the longest kit reference in an error text.
	maxKitText = 200
)

// KitPlaceholderFormat is the format of the placeholder of a kit binding.
const KitPlaceholderFormat = "sandpit-kit-%s"

// ErrKitOAuth tells that a kit credential uses a part of the oauth form
// of credential@1 that Sandpit does not apply: passthrough, which would
// give the real token to the sandbox. ServiceFromKit wraps it.
var ErrKitOAuth = errors.New("Sandpit does not apply oauth passthrough of credential@1, because the real token would go into the sandbox")

// KitBinding is the kit part of the binding of a kit credential. The
// JSON form keeps only the secret name: a binding that a daemon loads is
// inactive.
type KitBinding struct {
	// Secret is the name of the secret in the secret store: the service
	// of the request.
	Secret string `json:"secret"`

	// active is the definition of the current phase, or nil when the
	// binding is inactive.
	active atomic.Pointer[compiledService]
}

// KitBindingName returns the Service of the binding of the kit credential
// service: KitPrefix and the secret name.
func KitBindingName(service string) string { return KitPrefix + service }

// kitReservedEnv are guest variables that a kit credential cannot use, in
// addition to the variables that a custom secret cannot use (reservedEnv).
// The guest or the sbx@1 environment sets them.
var kitReservedEnv = []string{
	"HOSTNAME", "USER", "LOGNAME", "SHELL", "PWD", "TERM",
	"IS_SANDBOX", "SANDBOX_NAME", "SANDBOX_ID", "WORKSPACE_DIR",
}

// kitForbiddenHeaders are headers that an inject rule cannot write: the
// proxy and the HTTP framing use them.
var kitForbiddenHeaders = []string{
	"host", "content-length", "transfer-encoding", "content-encoding",
	"connection", "keep-alive", "proxy-connection", "proxy-authorization",
	"proxy-authenticate", "te", "trailer", "upgrade", "expect",
}

// ServiceFromKit converts the credential request c of the kit kit to the
// Service of its binding for one phase (install or runtime):
//
//   - The Name is KitBindingName(c.Service).
//   - An apiKey with a name gives the guest variable EnvVars = [name].
//     An inject-only apiKey (no name) gives no guest variable. The guest
//     variable always gets the placeholder, never the value, also when
//     the request does not set proxyManaged.
//   - An inject rule with a header and a format gives a rule of the kind
//     InjectFormat. With no format, or with the format "%s", it gives
//     InjectHeader. The scheme "basic" gives InjectBasicPassword with
//     the username as BasicUser.
//   - Each inject domain is a host of the service, with its rule.
//   - The oauth form (oauth.NewKitProvider) adds its resource hosts and
//     the host of its token endpoint to the hosts, and Authorization to
//     the owned headers. The inject domains are resource hosts too. A
//     token endpoint with no path cannot be on a resource host.
//
// It checks the request again, also what kits.Translate checks, so that
// a request that is not valid never binds a host. It refuses a domain
// that matches all hosts or a whole top-level domain, a header of the
// HTTP framing or of the proxy, and a guest variable that the guest or
// Sandpit needs. A request with oauth passthrough gives an error that
// wraps ErrKitOAuth. The error text never holds a domain, a header, a
// format, a user name, a sentinel or a value of the request.
func ServiceFromKit(kit string, c spec.Credential, phase string) (Service, error) {
	who := "a credential"
	if secrets.ValidName(c.Service) {
		who = "the credential " + c.Service
	}
	if k := kitText(kit); k != "" {
		who += " of kit " + k
	}
	fail := func(format string, args ...any) (Service, error) {
		return Service{}, fmt.Errorf(who+": "+format, args...)
	}
	switch {
	case !secrets.ValidName(c.Service):
		return fail("the service is not a valid secret name")
	case phase != kitPhaseInstall && phase != kitPhaseRuntime:
		return fail("the phase must be %s or %s", kitPhaseInstall, kitPhaseRuntime)
	case !slices.Contains(c.Phase, phase):
		return fail("the request does not ask for the %s phase", phase)
	case c.OAuth != nil && c.OAuth.Passthrough:
		return Service{}, fmt.Errorf("%s: %w", who, ErrKitOAuth)
	case c.APIKey == nil && c.OAuth == nil:
		return fail("the request has no apiKey and no oauth")
	}
	svc := Service{
		Name:              KitBindingName(c.Service),
		Hosts:             []string{},
		Inject:            []InjectRule{},
		OwnedHeaders:      []string{},
		PlaceholderFormat: KitPlaceholderFormat,
		Phase:             4,
		available:         true,
	}
	if k := c.APIKey; k != nil {
		switch {
		case k.Name != "" && !validKitEnv(k.Name):
			return fail("the apiKey name is not a guest variable that a kit credential can use")
		case k.Name != "":
			svc.EnvVars = []string{k.Name}
		case len(k.Inject) == 0:
			return fail("the apiKey has no name and no inject rule")
		}
		if len(k.Inject) > maxKitInject {
			return fail("the apiKey has %d inject rules; the limit is %d", len(k.Inject), maxKitInject)
		}
		for i, inj := range k.Inject {
			host, ok := kitDomain(inj.Domain)
			switch {
			case !ok:
				return fail("inject rule %d does not have the domain of a host", i)
			case slices.Contains(svc.Hosts, host):
				return fail("inject rule %d has the domain of an earlier rule; give one rule for each domain", i)
			}
			rule := InjectRule{Hosts: []string{host}}
			owned := ""
			switch {
			case inj.Scheme == "basic":
				if inj.Header != "" || inj.Format != "" {
					return fail("inject rule %d has the basic scheme and a header; use one of them", i)
				}
				if !validKitUser(inj.Username) {
					return fail("inject rule %d has a username that Basic auth cannot carry", i)
				}
				rule.Kind, rule.BasicUser, owned = InjectBasicPassword, inj.Username, "authorization"
			case inj.Scheme != "":
				return fail("inject rule %d has a scheme that is not basic", i)
			case inj.Username != "":
				return fail("inject rule %d has a username without the basic scheme", i)
			case inj.Header == "":
				return fail("inject rule %d has no header and no scheme", i)
			case !validKitHeader(inj.Header):
				return fail("inject rule %d has a header name that is not valid or that the proxy uses", i)
			case inj.Format == "" || inj.Format == "%s":
				rule.Kind, rule.Header, owned = InjectHeader, inj.Header, strings.ToLower(inj.Header)
			case !validKitFormat(inj.Format):
				return fail("inject rule %d has a format without exactly one %%s, or with characters that a header cannot have", i)
			default:
				rule.Kind, rule.Header, rule.Format, owned = InjectFormat, inj.Header, inj.Format, strings.ToLower(inj.Header)
			}
			svc.Hosts = append(svc.Hosts, host)
			svc.Inject = append(svc.Inject, rule)
			if !slices.Contains(svc.OwnedHeaders, owned) {
				svc.OwnedHeaders = append(svc.OwnedHeaders, owned)
			}
		}
	}
	if c.OAuth != nil {
		ko, err := kitOAuthOf(c.Service, c.OAuth, svc.Hosts)
		if err != nil {
			return fail("%s", err.Error())
		}
		for _, h := range append(slices.Clone(ko.resource), ko.token...) {
			if !slices.Contains(svc.Hosts, h) {
				svc.Hosts = append(svc.Hosts, h)
			}
		}
		if !slices.Contains(svc.OwnedHeaders, "authorization") {
			svc.OwnedHeaders = append(svc.OwnedHeaders, "authorization")
		}
		svc.kitOAuth = ko
	}
	return svc, nil
}

// kitOAuth is the oauth form of a kit credential.
type kitOAuth struct {
	// p is the checked oauth form.
	p *oauth.KitProvider
	// resource are the resource hosts: the resourceHosts of the request
	// and the inject domains, in the normal form of kitDomain. token has
	// the host of the token endpoint, or nothing.
	resource []string
	token    []string

	// The fields below are set by compileKit.

	// prov is the OAuth provider of the binding: its API hosts are the
	// resource hosts, and its token host is the host of the token
	// endpoint.
	prov *oauthProvider
	// api is the definition with only the inject domains, for a text
	// value.
	api *compiledService
}

// kitOAuthOf checks the oauth form o of the kit credential service. inject
// are the inject domains of the apiKey. The error text never holds a value
// of the request.
func kitOAuthOf(service string, o *spec.OAuth, inject []string) (*kitOAuth, error) {
	kp, err := oauth.NewKitProvider(service, o)
	if err != nil {
		// The texts of NewKitProvider are fixed.
		return nil, fmt.Errorf("the oauth form is not valid: %w", err)
	}
	if len(o.ResourceHosts) > maxKitInject {
		return nil, fmt.Errorf("the oauth form has %d resource hosts; the limit is %d", len(o.ResourceHosts), maxKitInject)
	}
	ko := &kitOAuth{p: kp}
	for i, d := range o.ResourceHosts {
		host, ok := kitDomain(d)
		if !ok {
			return nil, fmt.Errorf("resource host %d of the oauth form does not have the domain of a host", i)
		}
		if !slices.Contains(ko.resource, host) {
			ko.resource = append(ko.resource, host)
		}
	}
	for _, h := range inject {
		if !slices.Contains(ko.resource, h) {
			ko.resource = append(ko.resource, h)
		}
	}
	if kp.HasTokenEndpoint() {
		th, ok := kitDomain(kp.TokenHostPattern())
		if !ok {
			return nil, errors.New("the token endpoint of the oauth form does not have the domain of a host")
		}
		ko.token = []string{th}
		if kp.TokenPath == "" {
			for _, h := range ko.resource {
				if p, err := parseHostPattern(h); err == nil && p.match(kp.TokenHost, kp.TokenPort) {
					return nil, errors.New("the token endpoint of the oauth form has no path, and its host is a resource host; give the path of the token endpoint")
				}
			}
		}
	}
	return ko, nil
}

// kitText returns a kit reference for an error text: printable ASCII
// only, at most maxKitText bytes.
func kitText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < maxKitText; i++ {
		if c := s[i]; c > ' ' && c < 0x7f {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// validKitEnv tells if name can be the guest variable of a kit
// credential: [A-Za-z_][A-Za-z0-9_]*, at most maxKitEnvName bytes, not a
// variable that the guest or Sandpit needs, and not a name that starts
// with SANDPIT or LD_ in any case.
func validKitEnv(name string) bool {
	if name == "" || len(name) > maxKitEnvName || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	up := strings.ToUpper(name)
	if strings.HasPrefix(up, "SANDPIT") || strings.HasPrefix(up, "LD_") {
		return false
	}
	return !slices.Contains(reservedEnv, up) && !slices.Contains(kitReservedEnv, up)
}

// kitDomain checks an inject domain and returns its normal form, in lower
// case. A domain is a host name or an IP address, with an optional
// ":port". A host name can start with a "*" or "**" label, and then has
// at least two more labels: "*.example.com" is valid, "*.com" and "**"
// are not. A "*" label in the middle and a "." at the end are not valid.
func kitDomain(d string) (string, bool) {
	if d == "" || len(d) > maxKitDomain || strings.HasSuffix(d, ".") || strings.Contains(d, ".:") {
		return "", false
	}
	d = strings.ToLower(d)
	p, err := parseHostPattern(d)
	if err != nil {
		return "", false
	}
	if p.ip.IsValid() {
		return d, true
	}
	wild := p.labels[0] == "*" || p.labels[0] == "**"
	for _, l := range p.labels[1:] {
		if l == "*" || l == "**" {
			return "", false
		}
	}
	if wild && len(p.labels) < 3 {
		return "", false
	}
	return d, true
}

// validKitHeader tells if h is a header name (an RFC 9110 token of at
// most maxKitHeader bytes) that an inject rule can write.
func validKitHeader(h string) bool {
	if h == "" || len(h) > maxKitHeader || !httpguts.ValidHeaderFieldName(h) {
		return false
	}
	return !slices.Contains(kitForbiddenHeaders, strings.ToLower(h))
}

// validKitFormat tells if f is a format with exactly one %s and no other
// verb ("%%" is a literal percent sign), at most maxKitFormat bytes, that
// gives a valid header value.
func validKitFormat(f string) bool {
	if len(f) > maxKitFormat {
		return false
	}
	values := 0
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			continue
		}
		if i+1 >= len(f) {
			return false
		}
		switch f[i+1] {
		case '%':
		case 's':
			values++
		default:
			return false
		}
		i++
	}
	return values == 1 && httpguts.ValidHeaderFieldValue(renderKitFormat(f, "x"))
}

// renderKitFormat returns the header value of the format f with the value
// v: v in place of %s, and "%" in place of "%%". It never reads v as a
// format.
func renderKitFormat(f, v string) string {
	var b strings.Builder
	b.Grow(len(f) + len(v))
	for i := 0; i < len(f); i++ {
		if f[i] == '%' && i+1 < len(f) {
			switch f[i+1] {
			case '%':
				b.WriteByte('%')
				i++
				continue
			case 's':
				b.WriteString(v)
				i++
				continue
			}
		}
		b.WriteByte(f[i])
	}
	return b.String()
}

// validKitUser tells if u can be the user name of Basic auth: at most
// maxKitUser bytes of printable ASCII, with no ":". It can be empty.
func validKitUser(u string) bool {
	if len(u) > maxKitUser {
		return false
	}
	for i := 0; i < len(u); i++ {
		if c := u[i]; c < ' ' || c > '~' || c == ':' {
			return false
		}
	}
	return true
}

// kitRuleHeaders returns the headers that a kit inject rule writes. A
// request loses only these headers before the proxy writes the value.
func kitRuleHeaders(r InjectRule) []string {
	switch r.Kind {
	case InjectHeader, InjectFormat:
		return []string{r.Header}
	case InjectBasicPassword:
		return []string{"authorization"}
	}
	return nil
}

// compileKit returns the compiled form of a Service from ServiceFromKit.
// It refuses a Service that ServiceFromKit did not make. The oauth form
// gets its provider and the definition of a text value.
func compileKit(s Service) (*compiledService, error) {
	if !s.Available() || !strings.HasPrefix(s.Name, KitPrefix) || !secrets.ValidName(strings.TrimPrefix(s.Name, KitPrefix)) {
		return nil, errors.New("a kit credential definition does not come from ServiceFromKit")
	}
	s = cloneService(s)
	if s.kitOAuth != nil {
		ko := *s.kitOAuth
		ko.resource, ko.token = slices.Clone(ko.resource), slices.Clone(ko.token)
		// The blocked endpoints of the built-in providers apply also to
		// a kit login: with the real access token, such an endpoint would
		// give a real credential to the guest (for example an API key).
		prov := &oauthProvider{p: oauth.Provider{Name: oauth.KitProviderName, Blocked: kitBlocked()}}
		if u := ko.p.TokenURL(); u != "" {
			prov.p.TokenURLs = []string{u}
		}
		for _, h := range ko.resource {
			p, err := parseHostPattern(h)
			if err != nil {
				return nil, fmt.Errorf("the kit credential %s has a host that is not valid", strings.TrimPrefix(s.Name, KitPrefix))
			}
			prov.api = append(prov.api, p)
		}
		for _, h := range ko.token {
			p, err := parseHostPattern(h)
			if err != nil {
				return nil, fmt.Errorf("the kit credential %s has a host that is not valid", strings.TrimPrefix(s.Name, KitPrefix))
			}
			prov.token = append(prov.token, p)
		}
		ko.prov = prov
		api := cloneService(s)
		api.kitOAuth = nil
		api.Hosts = nil
		for _, r := range api.Inject {
			api.Hosts = append(api.Hosts, r.Hosts...)
		}
		cs, err := compileKitHosts(api)
		if err != nil {
			return nil, err
		}
		ko.api = cs
		s.kitOAuth = &ko
	}
	return compileKitHosts(s)
}

// kitBlocked returns the blocked endpoints of all the built-in OAuth
// providers. Each endpoint names its host, so it blocks only requests to
// that host.
func kitBlocked() []oauth.Endpoint {
	var out []oauth.Endpoint
	for _, p := range oauth.Providers() {
		out = append(out, p.Blocked...)
	}
	return out
}

// compileKitHosts compiles the hosts and the inject rules of a kit
// credential definition.
func compileKitHosts(s Service) (*compiledService, error) {
	cs := &compiledService{svc: s}
	for _, h := range s.Hosts {
		p, err := parseHostPattern(h)
		if err != nil {
			return nil, fmt.Errorf("the kit credential %s has a host that is not valid", strings.TrimPrefix(s.Name, KitPrefix))
		}
		cs.hosts = append(cs.hosts, p)
	}
	for _, r := range s.Inject {
		var ps []hostPattern
		for _, h := range r.Hosts {
			p, err := parseHostPattern(h)
			if err != nil {
				return nil, fmt.Errorf("the kit credential %s has a host that is not valid", strings.TrimPrefix(s.Name, KitPrefix))
			}
			ps = append(ps, p)
		}
		if len(ps) == 0 {
			// A kit rule is always for its own domain, never for all
			// hosts of the service.
			return nil, fmt.Errorf("the kit credential %s has an inject rule with no host", strings.TrimPrefix(s.Name, KitPrefix))
		}
		cs.rules = append(cs.rules, ps)
	}
	return cs, nil
}

// kitSecrets returns the secret names of the kit bindings of the sandbox,
// or nil when it has none. A custom secret binding with one of these
// names is shadowed (see value.shadow).
func (s *Sandbox) kitSecrets() map[string]bool {
	if s == nil {
		return nil
	}
	var out map[string]bool
	for _, b := range s.Bindings {
		if b.Kit == nil || b.Custom {
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[b.Kit.Secret] = true
	}
	return out
}

// shadow makes the custom secret binding of v own no host, because a kit
// binding of the sandbox has the same secret. Its placeholder and its
// value are then a misuse in each request, and the proxy still removes
// the value from responses and records.
func (v *value) shadow() {
	v.cs = &compiledService{svc: Service{Name: v.b.Service}}
}

// isKitBinding tells if b is the binding of a kit credential.
func isKitBinding(b Binding) bool {
	return b.Kit != nil || strings.HasPrefix(b.Service, KitPrefix)
}

// newKitBinding makes the binding of the kit credential service, with a
// new placeholder.
func newKitBinding(service string) Binding {
	return Binding{
		Service:     KitBindingName(service),
		Placeholder: newPlaceholder(KitPlaceholderFormat),
		Kit:         &KitBinding{Secret: service},
	}
}

// EnsureKit makes the kit bindings of the sandbox fit services, the
// credential services of its kits. It adds a binding with a new
// placeholder for each service that has no binding, keeps each binding
// of a service in services with its placeholder, and removes the kit
// bindings of other services. A removed binding becomes inactive. It does
// not change the other bindings. It returns true when it changed a
// binding. A service that is not a valid secret name is an error, and the
// sandbox does not change then.
//
// EnsureKit never changes the Bindings slice in place: it gives the
// sandbox a new slice. Bindings are not safe for concurrent changes: the
// caller holds the lock of the sandbox, or changes a copy.
func (s *Sandbox) EnsureKit(services []string) (bool, error) {
	if s == nil {
		return false, errors.New("there is no credential state")
	}
	want := make(map[string]bool, len(services))
	for _, n := range services {
		if !secrets.ValidName(n) {
			return false, errors.New("a kit credential service is not a valid secret name")
		}
		want[n] = true
	}
	out := make([]Binding, 0, len(s.Bindings)+len(want))
	have := make(map[string]bool, len(want))
	var dropped []*KitBinding
	changed := false
	for _, b := range s.Bindings {
		if !isKitBinding(b) {
			out = append(out, b)
			continue
		}
		name := strings.TrimPrefix(b.Service, KitPrefix)
		if b.Custom || b.Kit == nil || b.Kit.Secret != name || b.Service != KitBindingName(name) ||
			b.Placeholder == "" || !want[name] || have[name] {
			if b.Kit != nil {
				dropped = append(dropped, b.Kit)
			}
			changed = true
			continue
		}
		have[name] = true
		out = append(out, b)
	}
	for _, n := range slices.Sorted(maps.Keys(want)) {
		if !have[n] {
			out = append(out, newKitBinding(n))
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	for _, k := range dropped {
		if !slices.ContainsFunc(out, func(b Binding) bool { return b.Kit == k }) {
			k.active.Store(nil)
		}
	}
	s.Bindings = out
	return true, nil
}

// ActivateKit makes the kit bindings of the sandbox fit one phase. defs
// are the definitions of the phase, from ServiceFromKit: each one makes
// the binding of its service active with the definition. Each other kit
// binding becomes inactive. A definition that ServiceFromKit did not
// make, two definitions of one service, and a definition with no binding
// are errors; the bindings do not change then.
func (s *Sandbox) ActivateKit(defs []Service) error {
	next := make(map[string]*compiledService, len(defs))
	for _, d := range defs {
		cs, err := compileKit(d)
		if err != nil {
			return err
		}
		if _, dup := next[d.Name]; dup {
			return fmt.Errorf("two definitions of the kit credential %s", strings.TrimPrefix(d.Name, KitPrefix))
		}
		next[d.Name] = cs
	}
	var bindings []Binding
	if s != nil {
		bindings = s.Bindings
	}
	for _, name := range slices.Sorted(maps.Keys(next)) {
		if !slices.ContainsFunc(bindings, func(b Binding) bool { return b.Kit != nil && !b.Custom && b.Service == name }) {
			return fmt.Errorf("the sandbox has no binding for the kit credential %s", strings.TrimPrefix(name, KitPrefix))
		}
	}
	for _, b := range bindings {
		if b.Kit != nil {
			b.Kit.active.Store(next[b.Service])
		}
	}
	return nil
}

// DeactivateKit makes each kit binding of the sandbox inactive.
func (s *Sandbox) DeactivateKit() {
	if s == nil {
		return
	}
	for _, b := range s.Bindings {
		if b.Kit != nil {
			b.Kit.active.Store(nil)
		}
	}
}

// KitActive tells if the binding of the kit credential service is active.
func (s *Sandbox) KitActive(service string) bool {
	b, ok := s.kitBinding(service)
	return ok && b.Kit.active.Load() != nil
}

// KitPlaceholder returns the placeholder of the binding of the kit
// credential service.
func (s *Sandbox) KitPlaceholder(service string) (string, bool) {
	b, ok := s.kitBinding(service)
	if !ok || b.Placeholder == "" {
		return "", false
	}
	return b.Placeholder, true
}

// kitBinding returns the binding of the kit credential service.
func (s *Sandbox) kitBinding(service string) (Binding, bool) {
	if s == nil {
		return Binding{}, false
	}
	name := KitBindingName(service)
	for _, b := range s.Bindings {
		if b.Kit != nil && !b.Custom && b.Service == name {
			return b, true
		}
	}
	return Binding{}, false
}

// HasKitValue tells if the secret store has a value for the kit
// credential service that the proxy can use as an API key: in the sandbox
// scope or the global scope, with at least MinCustomValue bytes after the
// white space at the start and the end is removed. An OAuth record is not
// such a value (see HasKitOAuth). The error is an error of the store. No
// error text holds the value.
func HasKitValue(store secrets.Store, sandbox, service string) (bool, error) {
	v, err := lookupKitValue(store, sandbox, service)
	switch {
	case err == nil:
		clear(v)
		return true, nil
	case errors.Is(err, secrets.ErrNotFound):
		return false, nil
	}
	return false, err
}

// HasKitOAuth tells if the value that the proxy reads for the kit
// credential service is an OAuth record (oauth.IsToken): the value of the
// sandbox scope, else the value of the global scope. The error is an
// error of the store. No error text holds the value.
func HasKitOAuth(store secrets.Store, sandbox, service string) (bool, error) {
	v, _, rec, err := lookupKitSecret(store, sandbox, service)
	clear(v)
	switch {
	case err == nil:
		return rec, nil
	case errors.Is(err, secrets.ErrNotFound):
		return false, nil
	}
	return false, err
}

// lookupKitSecret reads the value of a kit credential, with its scope: the
// sandbox scope first, then the global scope. rec is true for an OAuth
// record (oauth.IsToken). A value that is not an OAuth record has the
// rules of lookupKitValue.
func lookupKitSecret(store secrets.Store, sandbox, service string) (v []byte, scope string, rec bool, err error) {
	if !secrets.ValidName(service) {
		return nil, "", false, secrets.ErrNotFound
	}
	v, scope, err = lookupSecretScope(store, sandbox, service)
	if err != nil {
		return nil, "", false, err
	}
	if oauth.IsToken(v) {
		return v, scope, true, nil
	}
	if len(v) < MinCustomValue {
		clear(v)
		return nil, "", false, secrets.ErrNotFound
	}
	if svc, ok := LookupService(service); ok && ValueFormatOf(svc, v) != ValueText {
		clear(v)
		return nil, "", false, secrets.ErrNotFound
	}
	return v, scope, false, nil
}

// lookupKitValue reads the text value of a kit credential: the sandbox
// scope first, then the global scope. A missing value, or a value with
// fewer than MinCustomValue bytes, gives secrets.ErrNotFound: the proxy
// never writes a value that it cannot find again. An OAuth record and the
// value of a built-in service that is not one text (an AWS key) also give
// secrets.ErrNotFound: the proxy writes only one text, and a kit never
// gets the parts of an AWS key or the refresh token of a login as an API
// key.
func lookupKitValue(store secrets.Store, sandbox, service string) ([]byte, error) {
	v, _, rec, err := lookupKitSecret(store, sandbox, service)
	if err != nil {
		return nil, err
	}
	if rec {
		clear(v)
		return nil, secrets.ErrNotFound
	}
	return v, nil
}

// kitBound tells if the kit binding b binds the host: nil when it does,
// an error that wraps secrets.ErrNotFound when it does not, and another
// error when the store failed. Only an active binding binds hosts. An
// active binding with the oauth form binds its resource hosts and the
// host of its token endpoint also with no value, because the first login
// of the guest goes there before the value exists. Another host needs a
// text value.
func (i *Injector) kitBound(sandbox string, b Binding, host string, port uint16) error {
	cs := b.Kit.active.Load()
	if cs == nil || !cs.matchHost(host, port) {
		return secrets.ErrNotFound
	}
	if ko := cs.svc.kitOAuth; ko != nil && ko.prov != nil && ko.prov.matchHost(host, port) {
		return nil
	}
	v, err := lookupKitValue(i.store, sandbox, b.Kit.Secret)
	clear(v)
	return err
}

// kitProvider returns the name of the built-in OAuth provider of the
// service, or "".
func (i *Injector) kitProvider(service string) string {
	providers := i.providers
	if providers == nil {
		providers = defaultProviders
	}
	for _, op := range providers {
		if op.p.Service == service {
			return op.p.Name
		}
	}
	return ""
}

// loadKit reads a kit binding and its value. An inactive binding gets a
// definition with no host, so it owns no request, and its placeholder and
// value are a misuse in each request.
//
// With the oauth form, an OAuth record of the kit provider or of the
// built-in provider of the service owns the resource hosts and the host
// of the token endpoint. The guest has the sentinels of the kit for the
// tokens. With refresh, a record of the built-in provider that expires
// within OAuthRefreshMargin is refreshed on the host, as loadOAuth does.
// A text value owns only the inject domains. An inactive binding, or a
// binding with no oauth form, never writes the tokens of an OAuth record:
// the record is the same as no value, so that a kit never gets the tokens
// of a login as an API key. The tokens are still a misuse in a request to
// a host that the binding does not own, and the proxy removes them from
// the answers (kitRecordParts).
func (i *Injector) loadKit(ctx context.Context, sandbox string, b Binding, refresh bool) (value, error) {
	cs := b.Kit.active.Load()
	if cs == nil {
		cs = &compiledService{svc: Service{Name: b.Service}}
	}
	ko := cs.svc.kitOAuth
	v := value{b: b, cs: cs}
	real, scope, rec, err := lookupKitSecret(i.store, sandbox, b.Kit.Secret)
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		if ko != nil {
			v.prov = ko.prov
		}
		return v, nil
	case err != nil:
		if v.failed = helperFailure(err); v.failed == nil {
			return value{}, err
		}
		return v, nil
	case !rec:
		if ko != nil {
			v.cs = ko.api
		}
		v.real, v.scope = real, scope
		v.split()
		return v, nil
	case ko == nil:
		v.parts = kitRecordParts(real)
		clear(real)
		return v, nil
	}
	v.real, v.scope, v.format = real, scope, ValueOAuth
	t, perr := oauth.ParseToken(real)
	builtin := i.kitProvider(b.Kit.Secret)
	switch {
	case perr != nil:
		v.tokErr = perr
	case t.Provider != oauth.KitProviderName && (builtin == "" || t.Provider != builtin),
		t.Provider == oauth.KitProviderName && builtin != "":
		v.tokErr = errOAuthProvider
	default:
		v.tok = t
	}
	v.prov = ko.prov
	if v.tokErr == nil {
		if refresh && i.oauth != nil && v.tok.Provider == builtin && !v.tok.NeedsLogin && v.tok.RefreshToken != "" &&
			v.tok.ExpiresWithin(time.Now(), OAuthRefreshMargin) {
			// Wait for the refresh only when the access token has
			// expired, as loadOAuth does.
			if !v.tok.Expired(time.Now()) {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			n, _ := i.oauth.Fresh(ctx, scope, b.Kit.Secret, OAuthRefreshMargin)
			if n.Provider == v.tok.Provider && n.Validate() == nil {
				v.tok = n
			}
		}
		v.current = ko.p.GuestTokens(v.tok)
		v.access = []string{ko.p.AccessSentinel}
	}
	v.split()
	return v, nil
}

// kitRecordParts returns the tokens of the OAuth record real as the parts
// of a value with no real value: each one is Redacted in an answer. A
// record that does not parse is one part.
func kitRecordParts(real []byte) []secretPart {
	t, err := oauth.ParseToken(real)
	if err != nil {
		return []secretPart{{real: string(real), placeholder: Redacted}}
	}
	var out []secretPart
	for _, s := range []string{t.AccessToken, t.RefreshToken, t.IDToken} {
		if s != "" {
			out = append(out, secretPart{real: s, placeholder: Redacted})
		}
	}
	return out
}

// KitOAuthEndpoint returns the oauth form of the active kit binding of the
// sandbox whose token endpoint is host (with its port) and the escaped
// path. ok is false when no active binding has this token endpoint.
func (s *Sandbox) KitOAuthEndpoint(host, path string) (kp *oauth.KitProvider, ok bool) {
	if s == nil {
		return nil, false
	}
	h, port := splitRequestHost(host)
	if port == 0 {
		port = 443
	}
	for _, b := range s.Bindings {
		if b.Kit == nil || b.Custom {
			continue
		}
		cs := b.Kit.active.Load()
		if cs == nil || cs.svc.kitOAuth == nil {
			continue
		}
		if kp := cs.svc.kitOAuth.p; kp.IsTokenEndpoint(h, port, path) {
			return kp, true
		}
	}
	return nil, false
}

// KitCredentialFile makes the credential file f of the oauth form of the
// kit credential def (from ServiceFromKit) for the sandbox: the record of
// the secret store (the sandbox scope first, then the global scope), with
// the sentinels of the kit in the place of the tokens
// (oauth.KitProvider.RenderCredentialFile). ok is false when the value is
// not an OAuth record, or when f has no structure. The file never has a
// real token. An error of the store is returned as it is. Another error
// wraps ErrKitCredentialFile. No error text holds a value, a sentinel or a
// part of f.
func KitCredentialFile(store secrets.Store, sandbox string, def Service, f *spec.CredentialFile) (file []byte, ok bool, err error) {
	ko := def.kitOAuth
	if ko == nil {
		return nil, false, fmt.Errorf("%w: the kit credential definition has no oauth form", ErrKitCredentialFile)
	}
	if f == nil {
		return nil, false, nil
	}
	secret := strings.TrimPrefix(def.Name, KitPrefix)
	v, _, rec, err := lookupKitSecret(store, sandbox, secret)
	defer clear(v)
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case !rec:
		return nil, false, nil
	}
	t, err := oauth.ParseToken(v)
	if err != nil {
		return nil, false, fmt.Errorf("%w: the OAuth record of the kit credential %s is not valid", ErrKitCredentialFile, secret)
	}
	out, err := ko.p.RenderCredentialFile(f, t)
	switch {
	case errors.Is(err, oauth.ErrNoCredentialFile):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("%w: the kit credential %s: %w", ErrKitCredentialFile, secret, err)
	}
	return out, true, nil
}

// ErrKitCredentialFile tells that Sandpit cannot make the credential file
// of a kit credential from the record of the secret store, or from the
// structure of the kit.
var ErrKitCredentialFile = errors.New("cannot make the credential file of the kit credential")

// CheckKitCredentialFile checks that Sandpit can write the credential file
// f of the oauth form of the kit credential def (from ServiceFromKit): it
// renders f with the sentinels and no expiry time. A file with no
// structure is valid: there is nothing to write. The error wraps
// ErrKitCredentialFile, and its text never holds a part of f.
func CheckKitCredentialFile(def Service, f *spec.CredentialFile) error {
	ko := def.kitOAuth
	if ko == nil {
		return fmt.Errorf("%w: the kit credential definition has no oauth form", ErrKitCredentialFile)
	}
	if f == nil {
		return nil
	}
	out, err := ko.p.RenderCredentialFile(f, oauth.Token{})
	clear(out)
	switch {
	case errors.Is(err, oauth.ErrNoCredentialFile):
		return nil
	case err != nil:
		return fmt.Errorf("%w: %w", ErrKitCredentialFile, err)
	}
	return nil
}
