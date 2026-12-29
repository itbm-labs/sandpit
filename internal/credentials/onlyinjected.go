package credentials

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The setting credentials.only_injected.
//
// A policy that allows a model API lets each program in the sandbox use it,
// also with a key that is not from the user. A web page or a file can give
// the agent the key of an attacker, and tell it to upload the workspace to
// the account of that key. With the setting, the gateway decrypts the hosts
// below and sends a request only when it writes the credential itself, or
// when the request has no credential at all.

// HostKeys tells which credentials a request of a sandbox can have for a
// host.
type HostKeys int

const (
	// KeysAny lets a sandbox use a key of its own.
	KeysAny HostKeys = iota
	// KeysNotOwn lets a request pass with no credential, or with the one
	// that the gateway writes. A code host such as GitHub gives public
	// repositories to a request with no credential, and the token hosts take
	// the logins that the gateway handles.
	KeysNotOwn
	// KeysInjected lets a request pass only when the gateway writes its
	// credential. The hosts of the model APIs have this value.
	KeysInjected
)

// keylessServices are the built-in services whose hosts are of use with no
// credential.
var keylessServices = []string{"github"}

// codeHosts are the code hosts that take a token and that no built-in service
// binds.
var codeHosts = mustPatterns("uploads.github.com", "gist.github.com",
	"gitlab.com", "bitbucket.org", "api.bitbucket.org", "codeberg.org")

// modelHosts are the hosts of the model APIs that have no built-in service.
// Only a custom secret or a kit credential can bind them. The preset
// "balanced" has most of them: TestPresetKeyHosts compares the two lists.
var modelHosts = mustPatterns(
	"aiplatform.googleapis.com", "aiplatform.*.rep.googleapis.com",
	"codestral.mistral.ai", "**.api.openai.com",
	"api.deepseek.com",
	"api.cohere.com", "api.cohere.ai",
	"api.together.xyz", "api.together.ai",
	"api.fireworks.ai",
	"api.perplexity.ai",
	"api.cerebras.ai",
	"router.huggingface.co", "api-inference.huggingface.co",
	"**.openai.azure.com", "**.services.ai.azure.com", "**.cognitiveservices.azure.com",
)

// vertexSuffix is the end of the regional hosts of Vertex AI. A host
// pattern cannot have a part of a label.
const vertexSuffix = "-aiplatform.googleapis.com"

func mustPatterns(list ...string) []hostPattern {
	out := make([]hostPattern, len(list))
	for i, s := range list {
		p, err := parseHostPattern(s)
		if err != nil {
			panic("credentials: " + err.Error())
		}
		out[i] = p
	}
	return out
}

// HostKeys tells which credentials a request of a sandbox can have for host,
// with or without a port. The proxy must decrypt TLS for a host with another
// value than KeysAny. The injector reads the settings for each call.
func (i *Injector) HostKeys(host string) HostKeys {
	k, _ := i.hostKeys(host)
	return k
}

// hostKeys is HostKeys. It also returns the built-in service of the host, or
// "".
func (i *Injector) hostKeys(host string) (HostKeys, string) {
	if i == nil || i.settings == nil {
		return KeysAny, ""
	}
	c := i.settings().Credentials
	h, port := splitRequestHost(host)
	h = normalizeHost(h)
	if c.OwnKeys(h) {
		return KeysAny, ""
	}
	for _, name := range keylessServices {
		if compiled[name].matchHost(h, port) {
			return KeysNotOwn, name
		}
	}
	if matchAny(codeHosts, h, port) {
		return KeysNotOwn, ""
	}
	// In the order of the table, so that the result is always the same.
	for n := range builtin {
		cs := compiled[builtin[n].Name]
		if !cs.svc.Available() {
			continue
		}
		if cs.matchHost(h, port) {
			return KeysInjected, cs.svc.Name
		}
		if p := i.provider(cs.svc); p != nil {
			if matchAny(p.token, h, port) {
				return KeysNotOwn, cs.svc.Name
			}
			if p.isAPIHost(h, port) {
				return KeysInjected, cs.svc.Name
			}
		}
	}
	if matchAny(modelHosts, h, port) || strings.HasSuffix(h, vertexSuffix) {
		return KeysInjected, ""
	}
	return KeysAny, ""
}

// OwnKeyError tells that a request goes to a host that takes only the
// credential of the gateway, and that the gateway writes none into it. The
// proxy must not send the request. The text has no data from the request
// other than the host.
type OwnKeyError struct {
	// Host is the host of the request, with no port.
	Host string
	// Keys is the rule of the host.
	Keys HostKeys
	// Service is the built-in service of the host, or "".
	Service string
	// Unbound is true when the sandbox has no binding for Service, because
	// its agent does not use the service. Then a secret for the service has
	// no effect in the sandbox.
	Unbound bool
	// Login is true when the host takes only an OAuth login of the service.
	Login bool
	// OtherHosts is true when the sandbox has a secret for the service that
	// is not for this host. An API key does not work where a login does.
	OtherHosts bool
	// Custom is a custom secret of the sandbox that binds the host, and
	// whose placeholder the request does not have, or "".
	Custom string
	// Scope is the secret scope for the commands: the account of the
	// sandbox, or the global scope.
	Scope string
	// Own is true when the request has a credential that is neither from the
	// gateway nor a placeholder.
	Own bool
	// Plain is true for a request that is not HTTPS.
	Plain bool
}

// Error returns the reason of the block.
func (e *OwnKeyError) Error() string {
	s := "the setting credentials.only_injected lets a request to " + e.Host + " pass only with "
	if e.Keys == KeysNotOwn {
		s += "no credential or with "
	}
	s += "the credential that the gateway writes, and "
	switch {
	case e.Plain:
		s += "the gateway writes a credential only into HTTPS requests"
	case e.Custom != "":
		s += "the request does not have the placeholder of the custom secret " + e.Custom
	case e.OtherHosts:
		s += "the secret of the service " + e.Service + " is not for this host"
	case e.Unbound:
		s += "the agent of the sandbox does not use the service " + e.Service
	case e.Service != "":
		s += "the sandbox has no secret for the service " + e.Service
	default:
		s += "no secret of the sandbox is for this host"
	}
	return s
}

// Hint tells the user what to do. Its commands are for the host computer.
func (e *OwnKeyError) Hint() string {
	const run = "To let the gateway write your credential, run on the host:\n\n  sandpit secret "
	var s string
	switch {
	case e.Plain:
		s = "Use HTTPS for this host.\n"
	case e.Custom != "":
		s = "Send the placeholder of the custom secret " + e.Custom + " in the request. A variable of the\n" +
			"sandbox has it. \"sandpit secret ls\" on the host shows the name of the variable.\n"
	case e.Unbound && e.Login:
		s = "The agent of this sandbox does not use the service " + e.Service + ". Use a sandbox with an\n" +
			"agent that uses it.\n"
	case e.Unbound:
		s = "The agent of this sandbox does not use the service " + e.Service + ", so a secret for the\n" +
			"service has no effect here. Use a sandbox with an agent that uses the service, or\n" +
			"make a custom secret for this host. Run on the host:\n\n" +
			"  sandpit secret set-custom NAME --host " + e.hostArg() + "\n\n" +
			"Then start the agent again, and use the variable of the custom secret.\n"
	case e.Login:
		s = run + "login " + e.Service + secrets.ScopeFlag(e.Scope) + "\n"
	case e.Service != "":
		s = run + "set " + e.Service + secrets.ScopeFlag(e.Scope) + "\n"
	default:
		s = run + "set-custom NAME --host " + e.hostArg() + "\n"
	}
	return s + "\nTo let the sandboxes use other credentials for this host, add it to the setting\n" +
		"credentials.own_key_hosts. Data can then go to the account of any credential.\n"
}

// hostArg returns the host as an argument of a command. The guest chooses the
// first labels of a wildcard host.
func (e *OwnKeyError) hostArg() string {
	if slices.ContainsFunc(strings.Split(e.Host, "."), func(l string) bool { return !validLabel(l) || l[0] == '-' }) {
		return "HOST"
	}
	return e.Host
}

// credentialHeaders are the headers that carry a credential to a host of
// HostKeys, in lower case.
var credentialHeaders = []string{
	"authorization", "proxy-authorization", "x-api-key", "api-key", "x-goog-api-key",
	"x-goog-iam-authorization-token", "x-amz-security-token", "ocp-apim-subscription-key",
	"x-auth-token", "x-access-token", "private-token", "job-token", "deploy-token",
}

// credentialParams are the query parameters that carry a credential, in
// lower case. A presigned URL of AWS or Google has a credential and a
// signature.
var credentialParams = []string{
	"key", "api_key", "api-key", "apikey", "access_token", "oauth_token", "subscription-key",
	"token", "private_token", "job_token",
	"x-amz-credential", "x-amz-signature", "x-amz-security-token", "x-goog-credential", "x-goog-signature",
}

// edgeCookies are the cookies of the network in front of a host. They name
// no account, and a client without them can fail the check of that network.
var edgeCookies = []string{"__cf_bm", "__cflb", "_cfuvid", "cf_clearance"}

// wsKeyPrefix starts the WebSocket subprotocol with which a browser sends an
// API key to OpenAI.
const wsKeyPrefix = "openai-insecure-api-key."

// writesPlace tells if the gateway writes the value of o into a header or,
// with an empty header, into the query parameter param of a request to host.
func (v value) writesPlace(host string, port uint16, header, param string) bool {
	if v.b.Custom {
		if header == "" {
			return slices.Contains(v.places, PlaceQuery)
		}
		return slices.Contains(v.places, PlaceHeader)
	}
	rule, ok := v.cs.rule(host, port)
	if header == "" {
		// The gateway compares the name of the parameter as it is.
		return ok && param != "" && rule.QueryParam == param
	}
	owned := v.cs.svc.OwnedHeaders
	if v.b.Kit != nil && v.format != ValueOAuth {
		owned = kitRuleHeaders(rule)
	}
	return slices.ContainsFunc(owned, func(h string) bool { return strings.EqualFold(h, header) })
}

// onlyPlaceholder tells if the text s of a header, or with an empty header of
// a query parameter, is the placeholder p and no other credential: p itself,
// a scheme and p, or Basic credentials with p as the password, or as the user
// name when the password names no credential. The gateway replaces only p in
// some values, and a server can read each other part of the text as a
// credential. For the header "cookie", s is one cookie.
func onlyPlaceholder(s, p, header string) bool {
	if p == "" {
		return false
	}
	s = strings.TrimSpace(s)
	switch header {
	case "":
		return s == p
	case "cookie":
		_, v, _ := strings.Cut(s, "=")
		return strings.Trim(v, `"`) == p
	}
	scheme, rest, ok := strings.Cut(s, " ")
	if !ok {
		return s == p
	}
	if strings.EqualFold(scheme, "basic") {
		// A server can decode a text that basicAuth does not decode, so
		// only decoded credentials count.
		user, pass, _ := strings.Cut(basicAuth(s), ":")
		return pass == p || user == p && (pass == "" || pass == "x-oauth-basic")
	}
	return strings.TrimSpace(rest) == p && authScheme(scheme)
}

// authScheme tells if s can be the name of a scheme, such as Bearer or
// api-key. A longer text, or one with other characters, can be a key.
func authScheme(s string) bool {
	return len(s) <= 16 && !strings.ContainsFunc(s, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '-'
	})
}

// ownKeys removes from r, a request to host, each credential that is not from
// the gateway: the headers and the query parameters that carry a credential,
// the cookies of a login, and an API key in the WebSocket subprotocols. A
// value stays when it is only a placeholder of the owners, in a place that
// the gateway writes, or a sealed session token (see session.go). removed
// tells that it removed one other than a cookie: a client gets cookies also
// with no login. own tells that one of them is not only a placeholder of
// known.
func ownKeys(r *http.Request, host string, port uint16, owners []value, known []string) (removed, own bool) {
	drop := func(s, header string) {
		removed = true
		if s = strings.TrimSpace(s); s == "" {
			return
		}
		own = own || !slices.ContainsFunc(known, func(p string) bool {
			// A signature with the placeholder of an access key is no other
			// credential.
			return onlyPlaceholder(s, p, header) || p != "" && strings.HasPrefix(s, sigV4Algorithm+" Credential="+p+"/")
		})
	}
	keep := func(s, header, param string) bool {
		for _, o := range owners {
			if o.writesPlace(host, port, header, param) &&
				slices.ContainsFunc(o.placeholders(), func(p string) bool { return onlyPlaceholder(s, p, header) }) {
				return true
			}
			if header == "authorization" && o.sealed(s) {
				return true
			}
		}
		return false
	}
	for k, vs := range r.Header {
		lk := strings.ToLower(k)
		var left []string
		switch {
		case slices.Contains(credentialHeaders, lk):
			for _, v := range vs {
				if keep(v, lk, "") {
					left = append(left, v)
				} else {
					drop(v, lk)
				}
			}
		case lk == "cookie":
			for _, v := range vs {
				if v = keepCookies(v, func(c string) bool { return keep(c, lk, "") }); v != "" {
					left = append(left, v)
				}
			}
		case lk == "sec-websocket-protocol":
			for _, v := range vs {
				items := strings.Split(v, ",")
				n := len(items)
				items = slices.DeleteFunc(items, func(s string) bool {
					s = strings.TrimSpace(s)
					if len(s) < len(wsKeyPrefix) || !strings.EqualFold(s[:len(wsKeyPrefix)], wsKeyPrefix) {
						return false
					}
					drop(s[len(wsKeyPrefix):], "")
					return true
				})
				if len(items) == n {
					left = append(left, v)
					continue
				}
				if v = strings.TrimSpace(strings.Join(items, ",")); v != "" {
					left = append(left, v)
				}
			}
		default:
			continue
		}
		if len(left) == 0 {
			delete(r.Header, k)
		} else if len(left) != len(vs) || !slices.Equal(left, vs) {
			r.Header[k] = left
		}
	}
	if r.URL.RawQuery != "" {
		parts := strings.Split(r.URL.RawQuery, "&")
		n := len(parts)
		parts = slices.DeleteFunc(parts, func(part string) bool {
			k, v, _ := strings.Cut(part, "=")
			dk, err := url.QueryUnescape(k)
			if err != nil {
				dk = k
			}
			dv, err := url.QueryUnescape(v)
			if err != nil {
				dv = v
			}
			if !slices.Contains(credentialParams, strings.ToLower(strings.TrimSpace(dk))) || keep(dv, "", dk) {
				return false
			}
			drop(dv, "")
			return true
		})
		if len(parts) != n {
			r.URL.RawQuery = strings.Join(parts, "&")
		}
	}
	return removed, own
}

// keepCookies returns the edgeCookies of a Cookie header value, and the
// cookies that keep accepts.
func keepCookies(v string, keep func(string) bool) string {
	var left []string
	for c := range strings.SplitSeq(v, ";") {
		c = strings.TrimSpace(c)
		if name, _, _ := strings.Cut(c, "="); slices.Contains(edgeCookies, name) || keep(c) {
			left = append(left, c)
		}
	}
	return strings.Join(left, "; ")
}

// PrepareGuest is Prepare for a request of a guest. It also applies the
// setting credentials.only_injected: for a host with a rule (see
// Injector.HostKeys), it removes each credential of the request that is not
// from the gateway, and returns an *OwnKeyError when the rule does not let
// the request pass. OwnKeyRemoved tells that it removed one. A request of a
// component on the host uses Prepare, because the user chose its credential.
func (v *Values) PrepareGuest(r *http.Request, host string, tls bool) (*Misuse, error) {
	if v != nil {
		v.guest = true
	}
	return v.prepare(r, host, tls)
}

// OwnKeyRemoved tells that PrepareGuest removed a credential of the sandbox
// from a request that passes.
func (v *Values) OwnKeyRemoved() bool { return v != nil && v.ownRemoved }

// onlyInjected applies credentials.only_injected to a request to host, after
// the choice of the owners and before the gateway writes a value.
func (v *Values) onlyInjected(r *http.Request, host string, tls bool, owners []value) error {
	if v == nil || !v.guest {
		return nil
	}
	keys, svc := v.inj.hostKeys(host)
	if keys == KeysAny {
		return nil
	}
	h, port := splitRequestHost(host)
	e := &OwnKeyError{Host: normalizeHost(h), Keys: keys, Service: svc, Scope: secrets.ScopeGlobal, Plain: !tls}
	// writers are the owners whose value goes into the request.
	var writers []value
	for _, o := range owners {
		switch {
		case o.b.Custom && !customUsed(r, o):
			e.Custom = cmp.Or(e.Custom, o.b.Service)
		case o.real != nil || o.failed != nil:
			// For a helper that failed, prepare returns its error.
			writers = append(writers, o)
		case !o.b.Custom:
			// The request selects this binding (see selectOwner).
			e.Service = o.b.Service
		}
	}
	var known []string
	for _, x := range v.vals {
		known = append(known, x.placeholders()...)
	}
	removed, own := ownKeys(r, e.Host, port, writers, known)
	if len(writers) > 0 {
		v.ownRemoved = own
		return nil
	}
	if keys == KeysNotOwn && !removed {
		return nil
	}
	e.Own = own
	if e.Service != "" {
		scopes := secrets.LookupScopes(v.inj.store, v.sandbox, e.Service)
		e.Scope = scopes[len(scopes)-1]
		if cs, ok := compiled[e.Service]; ok {
			e.Login = !cs.matchHost(h, port)
		}
		e.Unbound = !slices.ContainsFunc(v.vals, func(x value) bool { return !x.b.Custom && x.b.Service == e.Service })
		e.OtherHosts = slices.ContainsFunc(v.vals, func(x value) bool {
			return !x.b.Custom && x.b.Service == e.Service && x.real != nil
		})
	}
	return e
}

// String returns the name of k, for tests and logs.
func (k HostKeys) String() string {
	switch k {
	case KeysAny:
		return "any"
	case KeysNotOwn:
		return "not own"
	case KeysInjected:
		return "injected"
	}
	return fmt.Sprintf("HostKeys(%d)", int(k))
}
