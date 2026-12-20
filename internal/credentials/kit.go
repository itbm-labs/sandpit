package credentials

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"golang.org/x/net/http/httpguts"

	"github.com/itbm/sandpit/internal/secrets"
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

// ErrKitOAuth tells that a kit credential uses the oauth form of
// credential@1, which this version of Sandpit does not apply.
// ServiceFromKit wraps it.
var ErrKitOAuth = errors.New("this version of Sandpit does not apply the oauth form of credential@1")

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
//
// It checks the request again, also what kits.Translate checks, so that
// a request that is not valid never binds a host. It refuses a domain
// that matches all hosts or a whole top-level domain, a header of the
// HTTP framing or of the proxy, and a guest variable that the guest or
// Sandpit needs. A request with oauth gives an error that wraps
// ErrKitOAuth. The error text never holds a domain, a header, a format,
// a user name or a value of the request.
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
	case c.OAuth != nil:
		return Service{}, fmt.Errorf("%s: %w", who, ErrKitOAuth)
	case c.APIKey == nil:
		return fail("the request has no apiKey")
	}
	k := c.APIKey
	svc := Service{
		Name:              KitBindingName(c.Service),
		Hosts:             []string{},
		Inject:            []InjectRule{},
		OwnedHeaders:      []string{},
		PlaceholderFormat: KitPlaceholderFormat,
		Phase:             4,
		available:         true,
	}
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
	return svc, nil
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
// It refuses a Service that ServiceFromKit did not make.
func compileKit(s Service) (*compiledService, error) {
	if !s.Available() || !strings.HasPrefix(s.Name, KitPrefix) || !secrets.ValidName(strings.TrimPrefix(s.Name, KitPrefix)) {
		return nil, errors.New("a kit credential definition does not come from ServiceFromKit")
	}
	s = cloneService(s)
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
// credential service that the proxy can use: in the sandbox scope or the
// global scope, with at least MinCustomValue bytes after the white space
// at the start and the end is removed. The error is an error of the store.
// No error text holds the value.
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

// lookupKitValue reads the value of a kit credential: the sandbox scope
// first, then the global scope. A missing value, or a value with fewer
// than MinCustomValue bytes, gives secrets.ErrNotFound: the proxy never
// writes a value that it cannot find again. The value of a built-in
// service that is not one text (an AWS key or an OAuth record) also gives
// secrets.ErrNotFound: the proxy writes only one text, and a kit never
// gets the parts of an AWS key or the refresh token of a login.
func lookupKitValue(store secrets.Store, sandbox, service string) ([]byte, error) {
	if !secrets.ValidName(service) {
		return nil, secrets.ErrNotFound
	}
	v, err := lookupSecret(store, sandbox, service)
	if err != nil {
		return nil, err
	}
	if len(v) < MinCustomValue {
		clear(v)
		return nil, secrets.ErrNotFound
	}
	if svc, ok := LookupService(service); ok && ValueFormatOf(svc, v) != ValueText {
		clear(v)
		return nil, secrets.ErrNotFound
	}
	return v, nil
}

// loadKit reads a kit binding and its value. An inactive binding gets a
// definition with no host, so it owns no request, and its placeholder and
// value are a misuse in each request.
func (i *Injector) loadKit(sandbox string, b Binding) (value, error) {
	cs := b.Kit.active.Load()
	if cs == nil {
		cs = &compiledService{svc: Service{Name: b.Service}}
	}
	v := value{b: b, cs: cs}
	real, err := lookupKitValue(i.store, sandbox, b.Kit.Secret)
	switch {
	case err == nil:
		v.real = real
		v.split()
	case !errors.Is(err, secrets.ErrNotFound):
		return value{}, err
	}
	return v, nil
}
