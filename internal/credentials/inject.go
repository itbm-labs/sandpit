package credentials

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

var errMisuse = errors.New("credential misuse")

// minRealLen is the shortest real value that the injector looks for in
// requests and responses. A shorter value would match ordinary text. Real
// API keys and tokens are much longer.
const minRealLen = 8

// Error tells what was blocked. It never contains a secret value.
func (m *Misuse) Error() string {
	if m.SameProvider {
		return fmt.Sprintf("The credential of service %s is not for this host of the same provider. The request had only a placeholder, and the gateway blocked it.", m.Service)
	}
	kind := "a placeholder"
	if m.Real {
		kind = "the real value"
	}
	what := "service"
	if m.Custom {
		what = "custom secret"
	}
	return fmt.Sprintf("credential misuse: %s of %s %s in the request %s to %s", kind, what, m.Service, m.Where, m.Host)
}

// Unwrap makes errors.Is(err, ErrMisuse) true for a *Misuse.
func (m *Misuse) Unwrap() error { return ErrMisuse }

// value is one binding of a sandbox with its secret, read for one request.
type value struct {
	b    Binding
	cs   *compiledService
	real []byte // nil when the secret does not exist
	// parts are the secret texts of real, each with the text that takes
	// its place in a response. A value of one text has one part. An aws
	// value has a part for each part of the key.
	parts []secretPart
	// aws is the parsed key of a value in the format ValueAWS. awsErr is
	// the parse error. The signer refuses to sign with a key that is not
	// valid.
	aws    AWSSecret
	awsErr error

	// scope is the secret scope of real.
	scope string
	// places are the places of a request where the value of a custom secret
	// goes (Custom.Places).
	places []string
	// failed is set when the credential helper of the secret failed. real
	// is then nil, and the requests to the hosts of the binding fail.
	failed *SecretError
	// prov is the OAuth provider of the service, or nil.
	prov *oauthProvider
	// format is ValueOAuth when real is an OAuth record, else "".
	format string
	// tok is the parsed OAuth record, and tokErr the parse error.
	tok    oauth.Token
	tokErr error
	// known are the OAuth placeholders that the sandbox got for the
	// service, of all generations. access are the ones that stand for an
	// access token. current are the current placeholders.
	known   []string
	access  []string
	current oauth.GuestTokens
}

// secretPart is one secret text of a value.
type secretPart struct {
	real string
	// placeholder takes the place of real in a response. It is Redacted
	// for a part that the guest has no placeholder for, and "" when the
	// binding has no placeholder.
	placeholder string
}

// InjectFormat is the injection kind that writes Header: Format, with the
// value in place of the one %s of Format and "%" in place of "%%". Kit
// credentials use it, for example with the format "Bearer %s". The proxy
// never reads the value as a format.
const InjectFormat = "format"

// load reads the bindings of the sandbox and their secrets. With refresh,
// it refreshes the OAuth records that expire soon (see loadOAuth).
func (i *Injector) load(ctx context.Context, sb *Sandbox, refresh bool) ([]value, error) {
	if sb == nil {
		return nil, nil
	}
	out := make([]value, 0, len(sb.Bindings))
	shadowed := sb.kitSecrets()
	for _, b := range sb.Bindings {
		if b.Custom {
			v, ok, err := i.loadCustom(sb.Name, b)
			if err != nil {
				return nil, err
			}
			if ok {
				if shadowed[b.Service] {
					// A kit credential of the sandbox has this secret.
					v.shadow()
				}
				out = append(out, v)
			}
			continue
		}
		if b.Kit != nil {
			v, err := i.loadKit(ctx, sb.Name, b, refresh)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			continue
		}
		cs, ok := compiled[b.Service]
		if !ok {
			continue
		}
		v := value{b: b, cs: cs, prov: i.bindingProvider(b, cs.svc)}
		real, scope, err := lookupSecretScope(i.store, sb.Name, b.Service)
		switch {
		case err == nil && !b.takes(cs.svc, real):
			// The agent of the sandbox cannot use an OAuth login.
		case err == nil:
			v.real, v.scope = real, scope
		case !errors.Is(err, secrets.ErrNotFound):
			if v.failed = helperFailure(err); v.failed == nil {
				return nil, err
			}
		}
		if v.prov != nil {
			i.loadOAuth(ctx, sb.Name, &v, refresh)
		}
		if v.real != nil {
			v.split()
		}
		out = append(out, v)
	}
	return out, nil
}

// loadCustom reads a custom secret binding and its value. It returns
// false when the binding has no valid definition.
func (i *Injector) loadCustom(sandbox string, b Binding) (value, bool, error) {
	c, cs, ok := customBinding(i.custom, sandbox, b)
	if !ok {
		return value{}, false, nil
	}
	v := value{b: b, cs: cs, scope: c.Scope, places: c.Places}
	real, err := lookupCustomValue(i.store, c)
	switch {
	case err == nil:
		v.real = real
		v.split()
	case !errors.Is(err, secrets.ErrNotFound):
		if v.failed = helperFailure(err); v.failed == nil {
			return value{}, false, err
		}
	}
	return v, true, nil
}

// split fills v.parts from v.real. A value in the format ValueAWS gets a
// part for the access key ID, the secret key and the session token. Each
// key part gets the placeholder of its guest variable. The session token
// gets Redacted, because the guest has no variable for it. An aws value
// that is not valid stays one part, so that the misuse checks still find
// it.
func (v *value) split() {
	if v.format == ValueOAuth {
		v.splitOAuth()
		return
	}
	if v.cs.svc.ValueFormat == ValueAWS {
		k, err := ParseAWSSecret(v.real)
		if err == nil {
			v.aws = k
			v.parts = []secretPart{
				{real: k.AccessKeyID, placeholder: v.b.varPlaceholder("AWS_ACCESS_KEY_ID")},
				{real: k.SecretAccessKey, placeholder: v.b.varPlaceholder("AWS_SECRET_ACCESS_KEY")},
			}
			if k.SessionToken != "" {
				v.parts = append(v.parts, secretPart{real: k.SessionToken, placeholder: Redacted})
			}
			if v.b.Placeholder == "" {
				for i := range v.parts {
					v.parts[i].placeholder = ""
				}
			}
			return
		}
		v.awsErr = err
	}
	v.parts = []secretPart{{real: string(v.real), placeholder: v.b.Placeholder}}
	if v.b.Custom {
		// The custom replacement also writes the value with a JSON or a
		// form escape. The proxy finds, scrubs and redacts each form
		// that it writes.
		for _, e := range []int{escapeJSON, escapeForm} {
			f := string(escapeValue(v.real, e))
			if !slices.ContainsFunc(v.parts, func(p secretPart) bool { return p.real == f }) {
				v.parts = append(v.parts, secretPart{real: f, placeholder: v.b.Placeholder})
			}
		}
	}
}

func (i *Injector) bound(sb *Sandbox, host string) bool {
	if sb == nil {
		return false
	}
	h, port := splitRequestHost(host)
	shadowed := sb.kitSecrets()
	for _, b := range sb.Bindings {
		var err error
		if b.Custom {
			if shadowed[b.Service] {
				// A kit credential of the sandbox has this secret.
				continue
			}
			c, cs, ok := customBinding(i.custom, sb.Name, b)
			if !ok || !cs.matchHost(h, port) {
				continue
			}
			_, err = lookupCustomValue(i.store, c)
		} else if b.Kit != nil {
			// Only an active kit binding binds hosts.
			err = i.kitBound(sb.Name, b, h, port)
		} else {
			cs, ok := compiled[b.Service]
			if !ok || !cs.svc.Available() {
				continue
			}
			if p := i.bindingProvider(b, cs.svc); p != nil && p.matchHost(h, port) {
				// The first login of an agent goes to these hosts, before
				// the secret exists.
				return true
			}
			if !cs.matchHost(h, port) {
				continue
			}
			var real []byte
			real, err = lookupSecret(i.store, sb.Name, b.Service)
			if err == nil && !b.takes(cs.svc, real) {
				continue
			}
		}
		if err == nil {
			return true
		}
		if !errors.Is(err, secrets.ErrNotFound) {
			// The store failed. Decrypt anyway, so that Prepare can
			// report the error for the request.
			return true
		}
	}
	return false
}

// needle is a value that must not go to the host of a request.
type needle struct {
	s       string
	service string
	real    bool
	// custom is true when service is the name of a custom secret.
	custom bool
	// place is set for the placeholder of a custom secret that binds the
	// host, but not the body. Only wrapRequestBody uses it.
	place *PlaceError
	// related is true for a placeholder of a built-in service in a request
	// to another host of its provider (see Misuse.SameProvider).
	related bool
}

func (i *Injector) prepare(r *http.Request, sb *Sandbox, host string, tls bool) (*Misuse, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("credentials: request has no URL")
	}
	v, err := i.values(r.Context(), sb, true)
	if err != nil {
		return nil, err
	}
	return v.prepare(r, host, tls)
}

// prepare is Values.Prepare. extra are more bindings that take one
// request from their rate limits together with the bindings that prepare
// writes (see PrepareRate).
func (v *Values) prepare(r *http.Request, host string, tls bool, extra ...string) (*Misuse, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("credentials: request has no URL")
	}
	if v == nil {
		return nil, nil
	}
	if v.err != nil {
		return nil, v.err
	}
	vals := v.vals
	if len(vals) == 0 {
		if err := v.onlyInjected(r, host, tls, nil); err != nil {
			return nil, err
		}
		return nil, v.takeRate(host, extra)
	}
	h, port := splitRequestHost(host)

	// A binding owns the request when its service is available and binds
	// the host, and the request is TLS. Plain HTTP requests have no owner.
	var owners []value
	var needles []needle
	hasRelated := false
	for _, v := range vals {
		owns := tls && v.cs.svc.Available() && v.ownsHost(h, port)
		if owns {
			owners = append(owners, v)
			continue
		}
		// The OAuth placeholders of the sandbox can go to the API and
		// token hosts of the provider also when the secret is now an API
		// key: an agent can still have the placeholders of an earlier
		// login, and the gateway answers its refresh.
		oauthHost := tls && v.cs.svc.Available() && v.prov != nil && v.prov.matchHost(h, port)
		related := tls && v.ofProvider(h, port)
		for _, p := range v.placeholders() {
			if oauthHost && slices.Contains(v.known, p) && !slices.Contains(v.b.placeholders(), p) {
				continue
			}
			needles = append(needles, needle{s: p, service: v.b.Service, custom: v.b.Custom, related: related})
			hasRelated = hasRelated || related
		}
		for _, p := range v.parts {
			if len(p.real) >= minRealLen {
				needles = append(needles, needle{s: p.real, service: v.b.Service, real: true, custom: v.b.Custom})
			}
		}
	}

	strict := needles
	if hasRelated {
		// The other values come first, so that a placeholder for a host of
		// its own provider does not hide a misuse in the same request.
		strict = slices.DeleteFunc(slices.Clone(needles), func(n needle) bool { return n.related })
	}
	m := findMisuse(r, strict, host)
	if m == nil && hasRelated {
		m = findMisuse(r, needles, host)
	}
	if m != nil {
		// The value can be in the host name, and the error has the host.
		m.Host = v.redact(m.Host)
		return m, nil
	}

	// When more than one built-in service owns the host, only one of them
	// writes its value.
	owners = selectOwner(r, owners, h, port)
	if err := v.onlyInjected(r, host, tls, owners); err != nil {
		return nil, err
	}

	// signer is the owner that signs the request with SigV4. It signs
	// last, because the signature covers the final body. replace are the
	// custom secret owners. They replace their placeholders after the
	// injection of the other owners and before the misuse wrapper of the
	// body. writers are the other owners that write their value, in the
	// order of the bindings. bindings are the names of the bindings whose
	// value goes into the request: each one takes one request from its
	// rate limit before the request changes.
	var signer *value
	var replace, writers []value
	var bindings []string
	var used []Use
	for i, o := range owners {
		if o.prov != nil && o.format != ValueOAuth && o.prov.p.IsBlocked(r.Method, h, r.URL.EscapedPath()) {
			// A blocked endpoint of the provider would make a real
			// credential for the guest: it gets no API key either, and
			// it loses the owned headers of the service, also when the
			// binding has no secret. injectOAuth does the same for an
			// OAuth record.
			for k := range r.Header {
				for _, oh := range o.cs.svc.OwnedHeaders {
					if strings.EqualFold(k, oh) {
						delete(r.Header, k)
					}
				}
			}
			continue
		}
		if o.failed != nil && (!o.b.Custom || customUsed(r, o)) {
			return nil, o.failed
		}
		if o.real == nil {
			// No secret: leave the request as the guest made it.
			continue
		}
		if o.format == ValueOAuth {
			writers = append(writers, o)
			if o.oauthUsed(r, h, port) {
				bindings = append(bindings, o.b.Service)
				used = append(used, o.use())
			}
			continue
		}
		rule, ok := o.cs.rule(h, port)
		if !ok {
			// No rule for the host: inject writes nothing.
			continue
		}
		switch rule.Kind {
		case InjectSigV4:
			if signer == nil {
				signer = &owners[i]
				bindings = append(bindings, o.b.Service)
				used = append(used, o.use())
			}
		case InjectReplace:
			pe, inBody := customPlace(r, o)
			if pe != nil {
				if !inBody {
					return nil, pe
				}
				needles = append(needles, needle{s: o.b.Placeholder, service: o.b.Service, custom: true, place: pe})
				continue
			}
			replace = append(replace, o)
			if customUsed(r, o) {
				bindings = append(bindings, o.b.Service)
			}
			if customInHead(r, o) {
				used = append(used, o.use())
			}
		case InjectSession:
			if sessionUsed(r, o, h) {
				writers = append(writers, o)
				bindings = append(bindings, o.b.Service)
			}
			if x := o.cs.svc.Session; x != nil && x.isExchange(r, h) {
				// Only the exchange endpoint gets the secret. Another
				// host can refuse a session token because it is old.
				used = append(used, o.use())
			}
		default:
			writers = append(writers, o)
			bindings = append(bindings, o.b.Service)
			used = append(used, o.use())
		}
	}
	if err := v.takeRate(host, append(bindings, extra...)); err != nil {
		return nil, err
	}
	for _, o := range writers {
		var err error
		if o.format == ValueOAuth {
			err = injectOAuth(r, o, h, port)
		} else if o.cs.svc.Session != nil {
			err = v.injectSession(r, o, h)
		} else {
			err = inject(r, o, h, port)
		}
		if err != nil {
			return nil, err
		}
	}
	if len(replace) > 0 {
		if err := v.replaceCustom(r, replace); err != nil {
			return nil, err
		}
	}

	v.used = used

	if len(needles) > 0 {
		wrapRequestBody(r, needles, v.redact(host))
	}
	if signer != nil {
		return v.signRequest(r, *signer, host)
	}
	return nil, nil
}

// selectOwner returns the owners of a request that write a value. Two
// built-in services can own the same host, for example github and copilot
// own api.github.com. Then only one of them writes its value:
//
//  1. The first binding whose placeholder is in one of the owned headers
//     of its service, or in the query parameter of its injection rule. In
//     a Basic auth value, the check uses the decoded credentials.
//  2. When the request has no such placeholder, the first binding that
//     has a secret, also when its credential helper failed.
//
// The order is the order of the bindings in the sandbox. A binding that
// the request selects by its placeholder stays the owner when it has no
// secret. The proxy then writes no value, and it never uses the secret of
// the other binding in its place. The other owners do not write a value,
// and their values are not a misuse, because their hosts include this
// host. The guest can only select one of the bindings that own the host,
// so the selection never gives a binding more hosts. The custom secret
// owners always stay, because each one replaces only its own placeholder.
func selectOwner(r *http.Request, owners []value, host string, port uint16) []value {
	var services []int
	for i, o := range owners {
		if !o.b.Custom {
			services = append(services, i)
		}
	}
	if len(services) < 2 {
		return owners
	}
	pick := -1
	for _, i := range services {
		if carriesPlaceholder(r, owners[i], host, port) {
			pick = i
			break
		}
	}
	if pick < 0 {
		for _, i := range services {
			if owners[i].real != nil || owners[i].failed != nil {
				pick = i
				break
			}
		}
	}
	out := make([]value, 0, len(owners)-len(services)+1)
	for i, o := range owners {
		if o.b.Custom || i == pick {
			out = append(out, o)
		}
	}
	return out
}

// carriesPlaceholder tells if a placeholder of the binding of o is in the
// request. It looks in the owned headers of the service, and in the query
// parameter of its rule for host. In a Basic auth value, it looks in the
// decoded credentials.
func carriesPlaceholder(r *http.Request, o value, host string, port uint16) bool {
	phs := o.placeholders()
	if len(phs) == 0 {
		return false
	}
	has := func(s string) bool {
		if s == "" {
			return false
		}
		for _, p := range phs {
			if strings.Contains(s, p) {
				return true
			}
		}
		return false
	}
	for k, vs := range r.Header {
		if !slices.ContainsFunc(o.cs.svc.OwnedHeaders, func(h string) bool { return strings.EqualFold(k, h) }) {
			continue
		}
		for _, hv := range vs {
			if has(hv) || has(basicAuth(hv)) {
				return true
			}
		}
	}
	rule, ok := o.cs.rule(host, port)
	if !ok || rule.QueryParam == "" || r.URL.RawQuery == "" {
		return false
	}
	for _, part := range strings.Split(r.URL.RawQuery, "&") {
		k, qv, _ := strings.Cut(part, "=")
		if dk, err := url.QueryUnescape(k); err != nil || dk != rule.QueryParam {
			continue
		}
		if dv, err := url.QueryUnescape(qv); err == nil && has(dv) {
			return true
		}
	}
	return false
}

// findMisuse looks for the needles in the URL and the headers of r.
func findMisuse(r *http.Request, needles []needle, host string) *Misuse {
	if len(needles) == 0 {
		return nil
	}
	find := func(where string, texts ...string) *Misuse {
		for _, t := range texts {
			if t == "" {
				continue
			}
			for _, n := range needles {
				if strings.Contains(t, n.s) {
					return n.misuse(host, where)
				}
			}
		}
		return nil
	}
	u := r.URL
	var user string
	if u.User != nil {
		user = u.User.String()
		if p, ok := u.User.Password(); ok {
			user += " " + u.User.Username() + " " + p
		} else {
			user += " " + u.User.Username()
		}
	}
	// Host names lose their case on the way, so they compare with no case.
	for _, h := range []string{host, u.Host} {
		if m := findFold("url", h, needles, host); m != nil {
			return m
		}
	}
	if m := find("url", user, u.Path, u.RawPath, u.EscapedPath(), u.Opaque, u.Fragment, unescape(u.Opaque)); m != nil {
		return m
	}
	if m := find("query", u.RawQuery, unescape(u.RawQuery)); m != nil {
		return m
	}
	// The request line of a server request. It holds the path and the
	// query again; a placeholder in the query was found above.
	if m := find("url", r.RequestURI, unescape(r.RequestURI)); m != nil {
		return m
	}
	if m := findFold("header", r.Host, needles, host); m != nil {
		return m
	}
	for _, hdr := range []http.Header{r.Header, r.Trailer} {
		for k, vs := range hdr {
			if m := findFold("header", k, needles, host); m != nil {
				return m
			}
			for _, v := range vs {
				if m := find("header", v, unescape(v), basicAuth(v)); m != nil {
					return m
				}
			}
		}
	}
	return nil
}

// findFold looks for the needles in a header name or a host name. These
// lose their case, so the compare ignores case.
func findFold(where, name string, needles []needle, host string) *Misuse {
	if name == "" {
		return nil
	}
	ln := strings.ToLower(name)
	for _, n := range needles {
		if strings.Contains(ln, strings.ToLower(n.s)) {
			return n.misuse(host, where)
		}
	}
	return nil
}

// misuse returns the Misuse for the needle in a request to host.
func (n needle) misuse(host, where string) *Misuse {
	return &Misuse{Service: n.service, Host: host, Where: where, Real: n.real, Custom: n.custom, SameProvider: n.related}
}

// unescape returns the percent-decoded form of s, or "" when s has no
// escapes or is not valid. The server decodes the URL, so a secret can hide
// in an escaped form.
func unescape(s string) string {
	if !strings.ContainsAny(s, "%+") {
		return ""
	}
	if d, err := url.QueryUnescape(s); err == nil {
		return d
	}
	if d, err := url.PathUnescape(s); err == nil {
		return d
	}
	return ""
}

// basicAuth returns the decoded credentials of a Basic auth value, or "".
func basicAuth(v string) string {
	const prefix = "basic "
	if len(v) <= len(prefix) || !strings.EqualFold(v[:len(prefix)], prefix) {
		return ""
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v[len(prefix):]))
	if err != nil {
		return ""
	}
	return string(b)
}

// inject writes the real value of v into r.
func inject(r *http.Request, v value, host string, port uint16) error {
	rule, ok := v.cs.rule(host, port)
	if !ok {
		return nil
	}
	real := string(v.real)
	if rule.Kind != InjectSigV4 && !httpguts.ValidHeaderFieldValue(real) {
		return fmt.Errorf("the secret of service %s has characters that an HTTP header cannot have", v.b.Service)
	}
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	owned := v.cs.svc.OwnedHeaders
	if v.b.Kit != nil {
		// A kit credential has one rule for each domain. A request loses
		// only the header of the rule of its host.
		owned = kitRuleHeaders(rule)
	}
	for k := range r.Header {
		for _, o := range owned {
			if strings.EqualFold(k, o) {
				delete(r.Header, k)
			}
		}
	}
	switch rule.Kind {
	case InjectHeader:
		r.Header.Set(rule.Header, real)
	case InjectFormat:
		r.Header.Set(rule.Header, renderKitFormat(rule.Format, real))
	case InjectBearer:
		r.Header.Set("Authorization", "Bearer "+real)
	case InjectBasicPassword:
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(rule.BasicUser+":"+real)))
	case InjectAnthropic:
		if strings.HasPrefix(real, "sk-ant-oat") {
			r.Header.Set("Authorization", "Bearer "+real)
		} else {
			r.Header.Set("X-Api-Key", real)
		}
	case InjectSigV4:
		// Values.prepare signs the request after all other changes.
		return fmt.Errorf("credential service %s signs requests with SigV4, which runs only as the last step of Prepare", v.b.Service)
	case InjectReplace:
		// Values.prepare replaces the placeholders of all custom secrets
		// in one step.
		return fmt.Errorf("custom secret %s replaces its placeholder, which runs only in Prepare", v.b.Service)
	case InjectSession:
		// Values.prepare writes the value or a session token.
		return fmt.Errorf("credential service %s has session tokens, which only Prepare writes", v.b.Service)
	default:
		return fmt.Errorf("credential service %s has an unknown injection kind %q", v.b.Service, rule.Kind)
	}
	if rule.QueryParam != "" && r.URL.RawQuery != "" {
		r.URL.RawQuery = replaceQueryParam(r.URL.RawQuery, rule.QueryParam, v.b.Placeholder, real)
		r.URL.ForceQuery = false
	}
	return nil
}

// replaceQueryParam replaces old with new in the values of the query
// parameter name. It removes the parameter when its value does not have old:
// it is then another key, as in an owned header. It keeps all other parts of
// the query as they are.
func replaceQueryParam(raw, name, old, new string) string {
	parts := strings.Split(raw, "&")
	changed := false
	out := parts[:0]
	for _, part := range parts {
		k, v, _ := strings.Cut(part, "=")
		if dk, err := url.QueryUnescape(k); err != nil || dk != name {
			out = append(out, part)
			continue
		}
		changed = true
		if dv, err := url.QueryUnescape(v); err == nil && old != "" && strings.Contains(dv, old) {
			out = append(out, k+"="+url.QueryEscape(strings.ReplaceAll(dv, old, new)))
		}
	}
	if !changed {
		return raw
	}
	return strings.Join(out, "&")
}

// wrapRequestBody makes the body of r fail with a *Misuse when it carries
// a needle, or with the *PlaceError of the needle. It also wraps GetBody, which the transport uses to send the
// body again.
func wrapRequestBody(r *http.Request, needles []needle, host string) {
	// The check of a body stops at the first value, so it cannot tell if
	// another value follows. Thus each value in a body is a full misuse.
	needles = slices.Clone(needles)
	pats := make([]string, len(needles))
	for i := range needles {
		needles[i].related = false
		pats[i] = needles[i].s
	}
	m := newMatcher(pats)
	if m == nil {
		return
	}
	// The matcher sorts and removes duplicates, so map each pattern back
	// to its needle.
	info := make([]needle, len(m.pats))
	for i, p := range m.pats {
		for _, n := range needles {
			if n.s == string(p) {
				info[i] = n
				break
			}
		}
	}
	trailer := r.Trailer
	wrap := func(body io.ReadCloser) io.ReadCloser {
		if body == nil || body == http.NoBody {
			return body
		}
		s := newStream(body, m, func(i int) ([]byte, error) {
			if pe := info[i].place; pe != nil {
				return nil, pe
			}
			return nil, info[i].misuse(host, "body")
		})
		if trailer != nil {
			// Trailers arrive with the end of the body.
			needles := slices.DeleteFunc(slices.Clone(needles), func(n needle) bool { return n.place != nil })
			s.atEOF = func() error {
				for k, vs := range trailer {
					if mu := findFold("header", k, needles, host); mu != nil {
						return mu
					}
					for _, v := range vs {
						for _, n := range needles {
							if strings.Contains(v, n.s) || strings.Contains(unescape(v), n.s) {
								return n.misuse(host, "header")
							}
						}
					}
				}
				return nil
			}
		}
		return readCloser{Reader: s, Closer: body}
	}
	r.Body = wrap(r.Body)
	if r.GetBody != nil {
		get := r.GetBody
		r.GetBody = func() (io.ReadCloser, error) {
			b, err := get()
			if err != nil {
				return nil, err
			}
			return wrap(b), nil
		}
	}
}

func (i *Injector) scrubResponse(resp *http.Response, sb *Sandbox) {
	if resp == nil {
		return
	}
	// On a store error, v knows no value, and its scrub replaces the
	// response.
	v, _ := i.values(context.Background(), sb, false)
	v.scrubResponse(resp)
}

func (v *Values) scrubResponse(resp *http.Response) {
	if resp == nil || v == nil {
		return
	}
	if v.err != nil {
		// The values are not known, so the response can carry one that
		// nothing can find. It must not reach the guest.
		failResponse(resp)
		return
	}
	v.sealResponse(resp)
	m, repl := v.scrubPairs()
	if m == nil {
		return
	}
	scrubHeader(resp.Header, m, repl)

	if resp.Body == nil || resp.Body == http.NoBody {
		scrubHeader(resp.Trailer, m, repl)
		return
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		// The body is the upgraded connection (an io.ReadWriteCloser),
		// for example a WebSocket. Its frames are not scrubbed, and the
		// body must keep its Write method.
		return
	}
	if ce := strings.TrimSpace(resp.Header.Get("Content-Encoding")); ce != "" && !strings.EqualFold(ce, "identity") {
		// A compressed body cannot be scrubbed as a stream with no
		// decompression, so only the headers are scrubbed. ScrubHost also
		// scrubs the compressed body of a bound host.
		scrubTrailerAtEOF(resp, m, repl, nil)
		return
	}
	scrubStream(resp, m, repl)
}

// scrubPairs returns the matcher of the real values and the placeholder of
// each of them, or nil when there is no value to find.
func (v *Values) scrubPairs() (*matcher, [][]byte) {
	pairs := make(map[string]string)
	for _, x := range v.vals {
		for _, p := range x.parts {
			if len(p.real) < minRealLen || p.placeholder == "" {
				continue
			}
			pairs[p.real] = p.placeholder
		}
	}
	for _, p := range v.session.secrets() {
		if len(p.real) >= minRealLen {
			pairs[p.real] = p.placeholder
		}
	}
	if len(pairs) == 0 {
		return nil, nil
	}
	olds := make([]string, 0, len(pairs))
	for o := range pairs {
		olds = append(olds, o)
	}
	m := newMatcher(olds)
	repl := make([][]byte, len(m.pats))
	for i, p := range m.pats {
		repl[i] = []byte(pairs[string(p)])
	}
	return m, repl
}

// scrubStream replaces the values in the body and the trailer of resp. The
// body changes as a stream.
func scrubStream(resp *http.Response, m *matcher, repl [][]byte) {
	s := newStream(resp.Body, m, func(i int) ([]byte, error) { return repl[i], nil })
	scrubTrailerAtEOF(resp, m, repl, s)
	if !sameLength(m, repl) {
		// The length can change, so the body has no known length.
		unknownLength(resp)
	}
}

// scrubTrailerAtEOF scrubs the response trailers when the body ends.
// With s nil, it wraps the body only for this.
func scrubTrailerAtEOF(resp *http.Response, m *matcher, repl [][]byte, s *stream) {
	if s == nil {
		if resp.Trailer == nil {
			return
		}
		s = newStream(resp.Body, &matcher{maxLen: 1}, nil)
	}
	s.atEOF = func() error {
		scrubHeader(resp.Trailer, m, repl)
		return nil
	}
	resp.Body = readCloser{Reader: s, Closer: resp.Body}
}

func scrubHeader(h http.Header, m *matcher, repl [][]byte) {
	for k, vs := range h {
		for j, v := range vs {
			if nv := replaceAll(v, m, repl); nv != v {
				h[k][j] = nv
			}
		}
	}
}

// maxSandboxSigV4Body is the most request body memory that the SigV4
// signer holds for one sandbox at the same time: 128 MiB. A request
// holds its body until the request ends.
const maxSandboxSigV4Body = 128 << 20

// The errors of signRequest. Each one has a fixed text.
var (
	errSigV4BodyBudget  = errors.New("the request bodies of this sandbox that wait for SigV4 signing use all of the 128 MiB limit; send the request again when other requests are complete")
	errAWSSecretExpired = errors.New("the aws secret has expired, so the gateway does not sign the request; set a new value with: sandpit secret set aws")
)

// sigV4Budget counts the request body bytes that the signer, or the custom
// replacement, holds for each sandbox. The zero value is ready to use.
type sigV4Budget struct {
	mu   sync.Mutex
	used map[string]int64
	// limit is the most bytes for one sandbox. Zero means
	// maxSandboxSigV4Body.
	limit int64
}

// max returns the most bytes for one sandbox.
func (b *sigV4Budget) max() int64 {
	if b.limit > 0 {
		return b.limit
	}
	return maxSandboxSigV4Body
}

// take reserves at most want bytes for the sandbox, and returns the
// number of bytes that it reserved. It never reserves more than the room
// that is left.
func (b *sigV4Budget) take(sandbox string, want int64) int64 {
	if b == nil || want <= 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(want, b.max()-b.used[sandbox])
	if n <= 0 {
		return 0
	}
	if b.used == nil {
		b.used = make(map[string]int64)
	}
	b.used[sandbox] += n
	return n
}

// give returns n reserved bytes of the sandbox.
func (b *sigV4Budget) give(sandbox string, n int64) {
	if b == nil || n <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	left := b.used[sandbox] - n
	if left <= 0 {
		delete(b.used, sandbox)
		return
	}
	b.used[sandbox] = left
}

// inUse returns the reserved bytes of the sandbox.
func (b *sigV4Budget) inUse(sandbox string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used[sandbox]
}

// holdUntilEnd keeps n reserved bytes of the sandbox until r ends: until
// its context is done, or, for a context with no end, until its body is
// closed.
func (b *sigV4Budget) holdUntilEnd(r *http.Request, sandbox string, n int64) {
	if b == nil || n <= 0 {
		return
	}
	var once sync.Once
	release := func() { once.Do(func() { b.give(sandbox, n) }) }
	if ctx := r.Context(); ctx.Done() != nil {
		context.AfterFunc(ctx, release)
		return
	}
	if r.Body == nil || r.Body == http.NoBody {
		release()
		return
	}
	r.Body = &releaseBody{ReadCloser: r.Body, release: release}
}

// releaseBody calls release when the body is closed.
type releaseBody struct {
	io.ReadCloser
	release func()
}

func (b *releaseBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

// signRequest signs r with the AWS key of the owner o. It reads the body
// of r into memory, through the misuse check of wrapRequestBody. The body
// of a signed request holds its room in the body limit of the sandbox
// until r ends. A refused request gives its room back at once.
func (v *Values) signRequest(r *http.Request, o value, host string) (*Misuse, error) {
	if o.awsErr != nil {
		return nil, errSigV4Credentials
	}
	now := time.Now()
	if o.aws.Expired(now) {
		return nil, errAWSSecretExpired
	}
	if sigV4StreamingBody(r.Header) {
		closeBody(r)
		return nil, requestError(http.StatusNotImplemented, errSigV4EventStream)
	}
	var want int64
	if r.Body != nil && r.Body != http.NoBody {
		switch {
		case r.ContentLength > maxSigV4Body:
			closeBody(r)
			return nil, requestError(http.StatusRequestEntityTooLarge,
				fmt.Errorf("%w: the limit is %d bytes", errSigV4BodyTooLarge, maxSigV4Body))
		case r.ContentLength > 0:
			want = r.ContentLength
		default:
			// The length is not known.
			want = maxSigV4Body
		}
	}
	budget := v.budget
	room := budget.take(v.sandbox, want)
	hash, err := bufferSigV4Body(r, room)
	if err != nil {
		budget.give(v.sandbox, room)
		var m *Misuse
		switch {
		case errors.As(err, &m):
			return m, nil
		case errors.Is(err, errSigV4BodyTooLarge) && room < want:
			return nil, requestError(http.StatusRequestEntityTooLarge, errSigV4BodyBudget)
		case errors.Is(err, errSigV4BodyTooLarge):
			return nil, requestError(http.StatusRequestEntityTooLarge, err)
		case errors.Is(err, errSigV4EventStream):
			return nil, requestError(http.StatusNotImplemented, err)
		}
		return nil, err
	}
	used := max(r.ContentLength, 0)
	budget.give(v.sandbox, room-used)
	if err := signSigV4(r, host, o.aws, hash, now); err != nil {
		// The proxy does not send a request that it cannot sign, so the
		// body gives its room back at once.
		budget.give(v.sandbox, used)
		switch {
		case errors.Is(err, errSigV4Credentials), errors.Is(err, errSigV4Host):
			return nil, err
		}
		// The other errors are about the request of the guest.
		return nil, requestError(http.StatusBadRequest, err)
	}
	budget.holdUntilEnd(r, v.sandbox, used)
	return nil, nil
}

// closeBody closes the body of a request that the proxy does not send.
func closeBody(r *http.Request) {
	if r.Body != nil && r.Body != http.NoBody {
		_ = r.Body.Close()
	}
}
