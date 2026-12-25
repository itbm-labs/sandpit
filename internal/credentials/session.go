package credentials

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
)

// Session tokens of an API key.
//
// Some agents send their API key only one time: an exchange endpoint of
// the provider gives session tokens for the key, and the agent sends these
// tokens in all other requests. A service with such an endpoint has a
// Session, and its rule has the kind InjectSession. The proxy then does
// this for the hosts of the service:
//
//   - A request to the exchange endpoint gets the real API key. No other
//     request gets it, so another endpoint cannot give a token to the
//     guest.
//   - The answer of the exchange endpoint never goes to the guest as it
//     is. The guest gets a placeholder for each session token, and no other
//     field of the answer.
//   - A placeholder in the Authorization header of another request becomes
//     the session token. The proxy sends each other Authorization header
//     as it is, for example the header of a login that the agent made
//     itself in the sandbox.
//   - A call that makes or reads another credential of the account gets the
//     status 403, because its answer would give a real credential to the
//     guest.
//
// The proxy keeps no session token. The placeholder holds the token,
// sealed with a key that comes from the API key (AES-256-GCM, with
// HKDF-SHA-256). The guest does not have the API key, so it cannot open
// the placeholder. A placeholder thus works after a restart of the daemon,
// and it stops to work when the API key changes. It works only in a
// sandbox that has the same API key.
//
// A session token is a JSON Web Token, or a text. The placeholder of a
// JSON Web Token has the real header and the real claims, because the
// agent reads the expiry time. Only the signature is sealed. A token with
// no valid signature has no use for the guest.

// SessionExchange describes the exchange endpoint of a service.
type SessionExchange struct {
	// Host and Path are the endpoint. The method is POST. Only a request
	// with exactly this path gets the API key.
	Host string `json:"host"`
	Path string `json:"path"`
	// Tokens are the fields of the JSON answer that hold a session token.
	Tokens []string `json:"tokens"`
	// Blocked are parts of names, in lower case. A request is blocked when
	// the last segment of its path has one of them.
	Blocked []string `json:"blocked,omitempty"`
}

const (
	// sessionMark starts the signature of a sealed JSON Web Token, and a
	// sealed text.
	sessionMark = "sandpit-session-"
	// maxSessionToken is the longest session token.
	maxSessionToken = 16 << 10
	// maxSessionAnswer is the largest answer of an exchange endpoint that
	// the proxy reads.
	maxSessionAnswer = 64 << 10
	// sessionInfo is the HKDF context. Change it with the form of the
	// placeholder.
	sessionInfo = "sandpit session token v1 "
)

// The errors of the session tokens. Each one has a fixed text.
var (
	errSessionToken   = errors.New("the session token is not valid")
	errSessionBlocked = errors.New("Sandpit does not let a sandbox make or read other credentials of the account; do this on the website of the provider")
)

// sessionState is the part of Values that a request with a session token
// changes.
type sessionState struct {
	mu sync.Mutex
	// exchange is the value whose API key went to its exchange endpoint,
	// or nil. The answer then has session tokens.
	exchange *value
	// parts are the session tokens of the request, with their
	// placeholders.
	parts []secretPart
}

// secrets returns the session tokens of the request.
func (s *sessionState) secrets() []secretPart {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.parts)
}

// sessionAEAD returns the cipher for the session tokens of an API key.
func sessionAEAD(service string, apiKey []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, apiKey, nil, sessionInfo+service, 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// cutJWT splits a JSON Web Token before its signature. head has no last
// ".". ok is false for a text that is not a JSON Web Token.
func cutJWT(token string) (head, sig string, ok bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[2] == "" {
		return "", "", false
	}
	for _, p := range parts[:2] {
		b, err := base64.RawURLEncoding.DecodeString(p)
		if err != nil || len(b) == 0 || b[0] != '{' || !json.Valid(b) {
			return "", "", false
		}
	}
	return parts[0] + "." + parts[1], parts[2], true
}

// sealSession returns the placeholder of a session token.
func sealSession(service string, apiKey []byte, token string) (string, error) {
	if token == "" || len(token) > maxSessionToken || !visibleASCII(token) {
		return "", errSessionToken
	}
	aead, err := sessionAEAD(service, apiKey)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce) // crypto/rand.Read never fails.
	head, secret, ok := cutJWT(token)
	if !ok {
		head, secret = "", token
	}
	out := sessionMark + base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(secret), []byte(head)))
	if ok {
		out = head + "." + out
	}
	return out, nil
}

// openSession returns the session token of a placeholder that sealSession
// made with the same API key. The text comes from the guest.
func openSession(service string, apiKey []byte, placeholder string) (string, bool) {
	// The base64 form of a token is a third longer than the token.
	if len(placeholder) > 2*maxSessionToken {
		return "", false
	}
	head, sealed := "", placeholder
	if i := strings.LastIndexByte(placeholder, '.'); i >= 0 {
		head, sealed = placeholder[:i], placeholder[i+1:]
	}
	sealed, ok := strings.CutPrefix(sealed, sessionMark)
	if !ok {
		return "", false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(sealed)
	if err != nil {
		return "", false
	}
	aead, err := sessionAEAD(service, apiKey)
	if err != nil || len(b) < aead.NonceSize() {
		return "", false
	}
	secret, err := aead.Open(nil, b[:aead.NonceSize()], b[aead.NonceSize():], []byte(head))
	if err != nil {
		return "", false
	}
	if head != "" {
		return head + "." + string(secret), true
	}
	return string(secret), true
}

// visibleASCII tells if s has only the characters "!" to "~", which each
// HTTP header can have.
func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// isExchange tells if r goes to the exchange endpoint.
func (x *SessionExchange) isExchange(r *http.Request, host string) bool {
	return r.Method == http.MethodPost && strings.EqualFold(host, x.Host) && r.URL.EscapedPath() == x.Path
}

// blocks tells if r is a call that makes or reads another credential. It
// compares in a loose form, so that another form of the path cannot get
// past it.
func (x *SessionExchange) blocks(r *http.Request) bool {
	p := r.URL.EscapedPath()
	// A server can decode a path more than one time.
	for range 3 {
		d, err := url.PathUnescape(p)
		if err != nil || d == p {
			break
		}
		p = d
	}
	name := strings.ToLower(path.Base(path.Clean("/" + p)))
	return slices.ContainsFunc(x.Blocked, func(s string) bool { return strings.Contains(name, s) })
}

// bearer returns the token of a Bearer authorization value.
func bearer(v string) (string, bool) {
	const prefix = "bearer "
	if len(v) <= len(prefix) || !strings.EqualFold(v[:len(prefix)], prefix) {
		return "", false
	}
	return strings.TrimSpace(v[len(prefix):]), true
}

// sessionToken returns the session token of the placeholder in the
// Authorization header of r, and the placeholder.
func (v value) sessionToken(r *http.Request) (token, placeholder string, ok bool) {
	for _, h := range r.Header.Values("Authorization") {
		p, is := bearer(h)
		if !is {
			continue
		}
		if t, opened := openSession(v.b.Service, v.real, p); opened {
			return t, p, true
		}
	}
	return "", "", false
}

// sealed tells if an Authorization value has a session token that the proxy
// sealed for the secret of v.
func (v value) sealed(auth string) bool {
	if v.b.Custom || v.cs == nil || v.cs.svc.Session == nil {
		return false
	}
	p, ok := bearer(auth)
	if !ok {
		return false
	}
	_, ok = openSession(v.b.Service, v.real, p)
	return ok
}

// sessionUsed tells if the proxy writes a value of o into r: the API key,
// or a session token.
func sessionUsed(r *http.Request, o value, host string) bool {
	x := o.cs.svc.Session
	if x == nil {
		return false
	}
	if x.isExchange(r, host) {
		return true
	}
	_, _, ok := o.sessionToken(r)
	return ok
}

// injectSession writes the API key or a session token of o into r. The
// caller has examined the request with sessionUsed.
func (v *Values) injectSession(r *http.Request, o value, host string) error {
	x := o.cs.svc.Session
	if x == nil {
		return fmt.Errorf("credential service %s has no exchange endpoint", o.b.Service)
	}
	if x.isExchange(r, host) {
		if !visibleASCII(string(o.real)) {
			return fmt.Errorf("the secret of service %s has characters that an HTTP header cannot have", o.b.Service)
		}
		r.Header.Set("Authorization", "Bearer "+string(o.real))
		// The proxy reads the answer.
		r.Header.Set("Accept-Encoding", "identity")
		v.session.mu.Lock()
		v.session.exchange = &o
		v.session.mu.Unlock()
		return nil
	}
	token, placeholder, ok := o.sessionToken(r)
	if !ok {
		return nil
	}
	if x.blocks(r) {
		return requestError(http.StatusForbidden, errSessionBlocked)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	v.session.mu.Lock()
	v.session.parts = append(v.session.parts, sessionParts(token, placeholder)...)
	v.session.mu.Unlock()
	return nil
}

// sessionParts returns the texts of a session token that a response must
// not have: the token, and the signature of a JSON Web Token.
func sessionParts(token, placeholder string) []secretPart {
	out := []secretPart{{real: token, placeholder: placeholder}}
	if _, sig, ok := cutJWT(token); ok {
		out = append(out, secretPart{real: sig, placeholder: Redacted})
	}
	return out
}

// sealResponse replaces the answer of an exchange endpoint with an answer
// that has placeholders for the session tokens. An answer that is not a
// success stays as it is. An answer that the proxy cannot read becomes an
// error, because it can hold a token.
func (v *Values) sealResponse(resp *http.Response) {
	v.session.mu.Lock()
	o := v.session.exchange
	v.session.mu.Unlock()
	if o == nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return
	}
	body, err := sealAnswer(resp, *o)
	status := resp.StatusCode
	if err != nil {
		status = http.StatusBadGateway
		body = []byte(`{"error":"Sandpit gateway: the answer of the provider to the API key is not valid."}`)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	if resp.Header == nil {
		resp.Header = http.Header{}
	}
	clear(resp.Header)
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Set("Cache-Control", "no-store")
	resp.Header.Set("Content-Length", fmt.Sprint(len(body)))
	resp.StatusCode = status
	resp.Status = fmt.Sprintf("%d %s", status, http.StatusText(status))
	resp.Trailer = nil
	resp.TransferEncoding = nil
	resp.ContentLength = int64(len(body))
	resp.Body = io.NopCloser(bytes.NewReader(body))
}

// sealAnswer returns the JSON answer for the guest: the token fields of the
// real answer, with placeholders.
func sealAnswer(resp *http.Response, o value) ([]byte, error) {
	if ce := strings.TrimSpace(resp.Header.Get("Content-Encoding")); ce != "" && !strings.EqualFold(ce, "identity") {
		return nil, errSessionToken
	}
	if resp.Body == nil {
		return nil, errSessionToken
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxSessionAnswer+1))
	if err != nil || len(b) > maxSessionAnswer {
		return nil, errSessionToken
	}
	var real map[string]json.RawMessage
	if err := json.Unmarshal(b, &real); err != nil {
		return nil, errSessionToken
	}
	out := make(map[string]string)
	for _, f := range o.cs.svc.Session.Tokens {
		raw, ok := real[f]
		if !ok || string(raw) == "null" {
			continue
		}
		var token string
		if err := json.Unmarshal(raw, &token); err != nil {
			return nil, errSessionToken
		}
		if out[f], err = sealSession(o.b.Service, o.real, token); err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, errSessionToken
	}
	return json.Marshal(out)
}
