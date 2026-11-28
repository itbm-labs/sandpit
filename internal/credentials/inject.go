package credentials

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpguts"

	"github.com/itbm/sandpit/internal/secrets"
)

var errMisuse = errors.New("credential misuse")

// minRealLen is the shortest real value that the injector looks for in
// requests and responses. A shorter value would match ordinary text. Real
// API keys and tokens are much longer.
const minRealLen = 8

// Error tells what was blocked. It never contains a secret value.
func (m *Misuse) Error() string {
	kind := "a placeholder"
	if m.Real {
		kind = "the real value"
	}
	return fmt.Sprintf("credential misuse: %s of service %s in the request %s to %s", kind, m.Service, m.Where, m.Host)
}

// Unwrap makes errors.Is(err, ErrMisuse) true for a *Misuse.
func (m *Misuse) Unwrap() error { return ErrMisuse }

// value is one binding of a sandbox with its secret, read for one request.
type value struct {
	b    Binding
	cs   *compiledService
	real []byte // nil when the secret does not exist
}

// load reads the bindings of the sandbox and their secrets.
func (i *Injector) load(sb *Sandbox) ([]value, error) {
	if sb == nil {
		return nil, nil
	}
	out := make([]value, 0, len(sb.Bindings))
	for _, b := range sb.Bindings {
		cs, ok := compiled[b.Service]
		if !ok {
			continue
		}
		v := value{b: b, cs: cs}
		real, err := lookupSecret(i.store, sb.Name, b.Service)
		switch {
		case err == nil:
			v.real = real
		case !errors.Is(err, secrets.ErrNotFound):
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (i *Injector) bound(sb *Sandbox, host string) bool {
	if sb == nil {
		return false
	}
	h, port := splitRequestHost(host)
	for _, b := range sb.Bindings {
		cs, ok := compiled[b.Service]
		if !ok || !cs.svc.Available() || !cs.matchHost(h, port) {
			continue
		}
		_, err := lookupSecret(i.store, sb.Name, b.Service)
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
}

func (i *Injector) prepare(r *http.Request, sb *Sandbox, host string, tls bool) (*Misuse, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("credentials: request has no URL")
	}
	v, err := i.values(sb)
	if err != nil {
		return nil, err
	}
	return v.prepare(r, host, tls)
}

func (v *Values) prepare(r *http.Request, host string, tls bool) (*Misuse, error) {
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
		return nil, nil
	}
	h, port := splitRequestHost(host)

	// A binding owns the request when its service is available and binds
	// the host, and the request is TLS. Plain HTTP requests have no owner.
	var owners []value
	var needles []needle
	for _, v := range vals {
		owns := tls && v.cs.svc.Available() && v.cs.matchHost(h, port)
		if owns {
			owners = append(owners, v)
			continue
		}
		if v.b.Placeholder != "" {
			needles = append(needles, needle{s: v.b.Placeholder, service: v.b.Service})
		}
		if len(v.real) >= minRealLen {
			needles = append(needles, needle{s: string(v.real), service: v.b.Service, real: true})
		}
	}

	if m := findMisuse(r, needles, host); m != nil {
		// The value can be in the host name, and the error has the host.
		m.Host = v.redact(m.Host)
		return m, nil
	}

	for _, v := range owners {
		if v.real == nil {
			// No secret: leave the request as the guest made it.
			continue
		}
		if err := inject(r, v, h, port); err != nil {
			return nil, err
		}
	}

	if len(needles) > 0 {
		wrapRequestBody(r, needles, v.redact(host))
	}
	return nil, nil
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
					return &Misuse{Service: n.service, Host: host, Where: where, Real: n.real}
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
			return &Misuse{Service: n.service, Host: host, Where: where, Real: n.real}
		}
	}
	return nil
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
	for k := range r.Header {
		for _, o := range v.cs.svc.OwnedHeaders {
			if strings.EqualFold(k, o) {
				delete(r.Header, k)
			}
		}
	}
	switch rule.Kind {
	case InjectHeader:
		r.Header.Set(rule.Header, real)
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
		return fmt.Errorf("credential service %s needs SigV4 signing, which comes in phase 2 of the Sandpit roadmap", v.b.Service)
	default:
		return fmt.Errorf("credential service %s has an unknown injection kind %q", v.b.Service, rule.Kind)
	}
	if rule.QueryParam != "" && v.b.Placeholder != "" && r.URL.RawQuery != "" {
		r.URL.RawQuery = replaceQueryParam(r.URL.RawQuery, rule.QueryParam, v.b.Placeholder, real)
		r.URL.ForceQuery = false
	}
	return nil
}

// replaceQueryParam replaces old with new in the values of the query
// parameter name. It keeps all other parts of the query as they are.
func replaceQueryParam(raw, name, old, new string) string {
	parts := strings.Split(raw, "&")
	changed := false
	for i, part := range parts {
		k, v, _ := strings.Cut(part, "=")
		dk, err := url.QueryUnescape(k)
		if err != nil || dk != name {
			continue
		}
		dv, err := url.QueryUnescape(v)
		if err != nil || !strings.Contains(dv, old) {
			continue
		}
		parts[i] = k + "=" + url.QueryEscape(strings.ReplaceAll(dv, old, new))
		changed = true
	}
	if !changed {
		return raw
	}
	return strings.Join(parts, "&")
}

// wrapRequestBody makes the body of r fail with a *Misuse when it carries
// a needle. It also wraps GetBody, which the transport uses to send the
// body again.
func wrapRequestBody(r *http.Request, needles []needle, host string) {
	pats := make([]string, len(needles))
	for i, n := range needles {
		pats[i] = n.s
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
			n := info[i]
			return nil, &Misuse{Service: n.service, Host: host, Where: "body", Real: n.real}
		})
		if trailer != nil {
			// Trailers arrive with the end of the body.
			s.atEOF = func() error {
				for k, vs := range trailer {
					if mu := findFold("header", k, needles, host); mu != nil {
						return mu
					}
					for _, v := range vs {
						for _, n := range needles {
							if strings.Contains(v, n.s) || strings.Contains(unescape(v), n.s) {
								return &Misuse{Service: n.service, Host: host, Where: "header", Real: n.real}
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
	v, _ := i.values(sb)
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
	pairs := make(map[string]string)
	sameLen := true
	for _, x := range v.vals {
		if len(x.real) < minRealLen || x.b.Placeholder == "" {
			continue
		}
		pairs[string(x.real)] = x.b.Placeholder
		if len(x.real) != len(x.b.Placeholder) {
			sameLen = false
		}
	}
	if len(pairs) == 0 {
		return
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
		// decompression, and the proxy must give the guest the bytes that
		// the server sent. The proxy asks the upstream for an identity
		// body for bound hosts, so this case is rare. Only the headers
		// are scrubbed.
		scrubTrailerAtEOF(resp, m, repl, nil)
		return
	}
	s := newStream(resp.Body, m, func(i int) ([]byte, error) { return repl[i], nil })
	scrubTrailerAtEOF(resp, m, repl, s)
	if !sameLen {
		// The length can change, so the body has no known length.
		resp.ContentLength = -1
		resp.Header.Del("Content-Length")
		if resp.ProtoMajor == 1 && resp.ProtoMinor >= 1 {
			resp.TransferEncoding = []string{"chunked"}
		}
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
