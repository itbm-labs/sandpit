package server

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/tokens"
)

// Authentication and authorisation of API requests.
//
// The request order of the handler is: logRequests, authenticate,
// refuseBrowsers, idempotency, the router, authorize (in apiMux), and then
// the handler with its own checks (authorizeCreate, authorizePublish,
// authorizePull, the cancel check of CancelOperation).
//
// authenticate finds the principal of a request: the transport of its
// connection and the token in the header "Authorization: Bearer <token>".
// The daemon never reads a token from a query. A request on the local
// socket with no token has the admin scope. A request with a token has the
// scope of the token. A request on the remote socket, on the TLS listener
// or on the HTTP listener needs a token. A missing or bad token gives 401
// unauthenticated. Authentication runs before the idempotency cache, so
// that a kept answer never goes to a caller that did not authenticate.
//
// authorize compares the scope of the principal with the scope of the
// operation (x-sandpit-scope, see scopes.go). A scope that is too low
// gives 403 forbidden with the reason insufficient_scope.

// Transports of the API. The daemon marks each connection with the
// transport of its listener (ConnContext).
const (
	// TransportLocal is the local socket: the Unix socket or the named
	// pipe of the daemon user. A request with no token has the admin
	// scope.
	TransportLocal = "local"
	// TransportSSH is the remote socket, which SSH clients reach through
	// "sandpit system dial-stdio". Each request needs a token.
	TransportSSH = "ssh"
	// TransportTLS is the TLS listener. Each request needs a token.
	TransportTLS = "tls"
	// TransportHTTP is the HTTP listener on a loopback address, for a
	// tunnel or a reverse proxy. Each request needs a token.
	TransportHTTP = "http"
)

// Limits of the authentication.
const (
	// authMaxFailures failed authentications from one source in
	// authWindow block the source for authBlock. The limit applies to
	// each address on the TLS listener, and to the remote socket and the
	// HTTP listener as a whole. On the HTTP listener, all clients have the
	// address of this computer, so there a valid token also works during a
	// block. The local socket has no limit: its user has the admin scope
	// with no token.
	authMaxFailures = 20
	authWindow      = time.Minute
	authBlock       = 30 * time.Second
	// authMaxSources is the largest number of sources that the limiter
	// keeps.
	authMaxSources = 4096
	// maxAuthHeader is the longest Authorization header that the daemon
	// reads.
	maxAuthHeader = 1024
	// maxCertSubject is the longest certificate subject that the system
	// information shows.
	maxCertSubject = 256
	// certURIScheme and certURITokenPrefix make the URI SAN
	// "sandpit:token:<id>" of a client certificate.
	certURIScheme      = "sandpit"
	certURITokenPrefix = "token:"
)

// transportKey is the context key of the transport of a connection.
type transportKey struct{}

// ConnContext returns a function for http.Server.ConnContext. The function
// marks each connection of the listener of the server with transport:
// TransportLocal, TransportSSH, TransportTLS or TransportHTTP. A connection
// with no mark counts as TransportLocal, and a request over TLS always counts as
// TransportTLS. Set it on every listener that is not the local socket.
// ConnContext panics when transport is not one of these values, so
// that a mistake shows when the daemon starts.
func ConnContext(transport string) func(ctx context.Context, c net.Conn) context.Context {
	switch transport {
	case TransportLocal, TransportSSH, TransportTLS, TransportHTTP:
	default:
		panic("server: unknown API transport " + strconv.Quote(transport))
	}
	return func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, transportKey{}, transport)
	}
}

// transportOf returns the transport of the connection of r. A request
// over TLS is always TransportTLS.
func transportOf(r *http.Request) string {
	if r.TLS != nil {
		return TransportTLS
	}
	if t, ok := r.Context().Value(transportKey{}).(string); ok && t != "" {
		return t
	}
	return TransportLocal
}

// principalOf returns the principal of r. ok is false when the context has
// no principal: then the request did not go through authenticate (a test
// that calls a handler directly).
func principalOf(r *http.Request) (principal, bool) {
	p, ok := r.Context().Value(principalKey{}).(principal)
	return p, ok
}

// requestInfo is what authenticate and the router learn about a request.
// logRequests puts it into the context, and logs it at the end of a
// remote request.
type requestInfo struct {
	transport string
	tokenID   string
	tokenName string
	pattern   string
	// blocked tells that the limiter refused the request.
	blocked bool
}

// requestInfoKey is the context key of the requestInfo of a request.
type requestInfoKey struct{}

// requestInfoOf returns the requestInfo of r, or nil.
func requestInfoOf(r *http.Request) *requestInfo {
	ri, _ := r.Context().Value(requestInfoKey{}).(*requestInfo)
	return ri
}

// authFailure is a failed authentication. tokenID, tokenName and scope are
// set when the daemon knows the token.
type authFailure struct {
	err *apiError
	// why is a short fixed text for the log.
	why       string
	idPart    string
	tokenID   string
	tokenName string
	scope     string
}

// authenticate finds the principal of each request and puts it into the
// request context. It refuses a request with no valid token (401), and a
// request from a source that the limiter blocks (503).
//
// Behind a tunnel, all clients of the HTTP listener are one source, and each
// program on the computer can send bad tokens to it. So a block of the HTTP
// listener does not stop a request with a valid token: else one bad client
// could lock out all the others. A token has 256 random bits, so the block is
// not what keeps an attacker from a guess. It limits the log and the events.
func (s *server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		transport := transportOf(r)
		source := authSource(transport, r)
		var wait time.Duration
		blocked := false
		if source != "" {
			wait, blocked = s.limiter.blocked(source)
		}
		if blocked && transport != TransportHTTP {
			writeBlocked(w, r, wait)
			return
		}
		p, active, fail := s.authenticateRequest(r, transport)
		if fail != nil && blocked {
			writeBlocked(w, r, wait)
			return
		}
		if fail != nil {
			s.authFailed(r, transport, source, fail)
			s.writeError(w, r, fail.err)
			return
		}
		if ri := requestInfoOf(r); ri != nil {
			ri.transport, ri.tokenID, ri.tokenName = p.transport, p.tokenID, p.tokenName
		}
		ctx := context.WithValue(r.Context(), principalKey{}, p)
		if active != nil {
			ctx = active.ctx
			defer active.done()
			ctx = context.WithValue(ctx, principalKey{}, p)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// writeBlocked sends the answer for a source that the limiter blocks for
// wait. The block has its own log line, so the refused requests are in the
// log only at the debug level. Else a program with no token could fill the
// log and push out the older lines. For the same reason, writeBlocked uses
// writeJSON and not writeError, which logs each 5xx answer.
func writeBlocked(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	if ri := requestInfoOf(r); ri != nil {
		ri.blocked = true
	}
	w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
	writeJSON(w, http.StatusServiceUnavailable, apiErrorBody(
		unavailable("the daemon blocks this source for a short time after too many failed authentications").
			withHint(fmt.Sprintf("Wait %d seconds, then try again with a valid token.", int(authBlock/time.Second)))))
}

// authenticateRequest finds the principal of r. With a token, it also
// returns the record of the request in the active requests of the token:
// a revoke of the token cancels the context of the record. The caller
// must call its done method at the end of the request.
func (s *server) authenticateRequest(r *http.Request, transport string) (principal, *activeRequest, *authFailure) {
	values := r.Header.Values("Authorization")
	switch {
	case len(values) == 0 && transport == TransportLocal:
		return principal{scope: string(tokens.ScopeAdmin), transport: transport}, nil, nil
	case len(values) == 0:
		return principal{}, nil, &authFailure{why: "no token", err: unauthenticated("this connection needs an API token").
			withHint("Send the header Authorization: Bearer TOKEN. An administrator makes a token on the server with: sandpit token create NAME --scope run")}
	case len(values) > 1:
		return principal{}, nil, &authFailure{why: "two headers", err: unauthenticated("the request has more than one Authorization header")}
	}
	value, ok := parseBearer(values[0])
	if !ok {
		return principal{}, nil, &authFailure{why: "bad header", err: unauthenticated("the Authorization header must be Bearer and a Sandpit token").
			withHint("Send the header Authorization: Bearer sandpit_ID_SECRET.")}
	}
	idPart, _, perr := tokens.Parse(value)
	if perr != nil {
		return principal{}, nil, &authFailure{why: "bad token", err: errTokenInvalid()}
	}
	store := s.opts.Tokens
	if store == nil {
		return principal{}, nil, &authFailure{why: "no token store", idPart: idPart, err: unauthenticated("the daemon cannot check API tokens").
			withHint("Look at the daemon log. Fix or remove the token file, then restart the daemon.")}
	}
	// Record the request before the check, so that a revoke after the
	// check always cancels the request.
	active := s.active.add(r.Context(), idPart)
	tok, err := store.Verify(value)
	if err != nil {
		active.done()
		f := &authFailure{why: "bad token", idPart: idPart, err: errTokenInvalid()}
		if errors.Is(err, tokens.ErrExpired) && tok.ID != "" {
			f.why = "expired"
			f.tokenID, f.tokenName, f.scope = tok.ID, tok.Name, string(tok.Scope)
			f.err = unauthenticated("the token %s (%s) expired", tok.ID, tok.Name).
				withHint("Ask an administrator for a new token: sandpit token create NAME")
		} else if known, gerr := store.Get(idPart); gerr == nil && known.ID == idPart {
			// The ID is known, but the secret is wrong.
			f.tokenID, f.tokenName, f.scope = known.ID, known.Name, string(known.Scope)
		}
		return principal{}, nil, f
	}
	p := principal{
		scope:     string(tok.Scope),
		transport: transport,
		token:     true,
		tokenID:   tok.ID,
		tokenName: tok.Name,
		roots:     tok.Roots,
		active:    active,
	}
	if transport == TransportTLS && r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		cert := r.TLS.PeerCertificates[0]
		id, found, valid := certTokenID(cert)
		if !valid || found && id != tok.ID {
			active.done()
			return principal{}, nil, &authFailure{why: "certificate", idPart: idPart, tokenID: tok.ID, tokenName: tok.Name, scope: string(tok.Scope),
				err: unauthenticated("the token does not belong to the client certificate").
					withHint("Use the token of the client bundle of this certificate.")}
		}
		p.certSubject = cleanSubject(cert.Subject.String())
	}
	if !tok.Scope.Valid() {
		active.done()
		return principal{}, nil, &authFailure{why: "bad scope", idPart: idPart, err: errTokenInvalid()}
	}
	if !tok.ExpiresAt.IsZero() {
		active.setDeadline(tok.ExpiresAt)
	}
	return p, active, nil
}

// errTokenInvalid is the error for a token that the daemon does not know.
func errTokenInvalid() *apiError {
	return unauthenticated("the token is not valid or revoked").
		withHint("Check the token, or ask an administrator for a new one.")
}

// authFailed records a failed authentication: a log line, a token event,
// and a failure in the limiter of the source. The log and the event have
// the ID part of the token at most, never its value.
func (s *server) authFailed(r *http.Request, transport, source string, f *authFailure) {
	s.log.Warn("refused an API request: authentication failed", "transport", transport, "source", source,
		"token_id", f.idPart, "reason", f.why, "method", r.Method, "path", logPath(r))
	s.opts.Bus.Publish(events.Event{Type: events.TypeToken, Data: events.TokenEvent{
		Action:    events.TokenRefused,
		ID:        f.tokenID,
		Name:      f.tokenName,
		Scope:     f.scope,
		Transport: transport,
	}})
	if source == "" {
		return
	}
	if s.limiter.fail(source) {
		s.log.Warn("blocked an API source after too many failed authentications", "transport", transport, "source", source,
			"failures", authMaxFailures, "block_seconds", int(authBlock/time.Second))
		s.opts.Bus.Alert("", events.Alert{
			Kind: events.AlertAuthBlocked,
			Message: fmt.Sprintf("%d failed authentications in a minute: the daemon blocks the source for %d seconds",
				authMaxFailures, int(authBlock/time.Second)),
			Details: map[string]string{"transport": transport, "source": source},
		})
	}
}

// logPath returns the path of r for a log line. A path that has the
// prefix of a token value (for example a token value that a user gave as
// a token ID by mistake) gives the route pattern in its place, so that no
// token value gets into the log.
func logPath(r *http.Request) string {
	if !strings.Contains(r.URL.Path, tokens.Prefix) {
		return r.URL.Path
	}
	if ri := requestInfoOf(r); ri != nil && ri.pattern != "" {
		return ri.pattern
	}
	return "(hidden)"
}

// authSource returns the source of r for the limiter of failed
// authentications: the address on the TLS listener, the remote socket or the
// HTTP listener as a whole, and "" for the local socket, which has no limit.
func authSource(transport string, r *http.Request) string {
	switch transport {
	case TransportLocal:
		return ""
	case TransportTLS:
		host := r.RemoteAddr
		if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			host = h
		}
		return "tls:" + host
	}
	return transport
}

// parseBearer returns the token of an Authorization header value with the
// scheme Bearer (RFC 6750). The scheme is not case-sensitive. The token
// must be a b64token: letters, digits and "-._~+/", then optional "=". ok
// is false for any other value.
func parseBearer(h string) (token string, ok bool) {
	if len(h) > maxAuthHeader {
		return "", false
	}
	scheme, rest, found := strings.Cut(h, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimLeft(rest, " ")
	if token == "" {
		return "", false
	}
	eq := false
	for i := 0; i < len(token); i++ {
		c := token[i]
		switch {
		case c == '=':
			eq = true
		case eq:
			// Only "=" can follow "=".
			return "", false
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9',
			c == '-', c == '.', c == '_', c == '~', c == '+', c == '/':
		default:
			return "", false
		}
	}
	if token[0] == '=' {
		return "", false
	}
	return token, true
}

// certTokenID returns the token ID of the URI SAN "sandpit:token:<id>" of
// cert. found is false when the certificate has no URI SAN with the scheme
// sandpit. valid is false when it has more than one, or one that is not a
// token ID: such a certificate must not authenticate.
func certTokenID(cert *x509.Certificate) (id string, found, valid bool) {
	for _, u := range cert.URIs {
		if u == nil || !strings.EqualFold(u.Scheme, certURIScheme) {
			continue
		}
		v, ok := strings.CutPrefix(u.Opaque, certURITokenPrefix)
		if found || !ok || !validTokenID(v) {
			return "", true, false
		}
		id, found = v, true
	}
	return id, found, true
}

// validTokenID tells if s has the form of a token ID: tokens.IDLength
// characters of lower-case base32.
func validTokenID(s string) bool {
	if len(s) != tokens.IDLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || '2' <= c && c <= '7') {
			return false
		}
	}
	return true
}

// cleanSubject makes a certificate subject safe to show: printable
// characters only, at most maxCertSubject bytes.
func cleanSubject(s string) string {
	var b strings.Builder
	for _, c := range s {
		if b.Len()+utf8.RuneLen(c) > maxCertSubject {
			break
		}
		if c < 0x20 || c == 0x7f || c >= 0x80 && c < 0xa0 || c == utf8.RuneError {
			c = '?'
		}
		b.WriteRune(c)
	}
	return b.String()
}

// authorize checks the scope of the principal of r against the scope of
// the route with the pattern. It returns nil when the principal can use
// the route.
func (s *server) authorize(r *http.Request, pattern string) *apiError {
	return needScope(r, s.scopes.need(pattern))
}

// insufficientScope is the error for a principal with a scope that is too
// low: 403 forbidden with the reason insufficient_scope.
func insufficientScope(need, have tokens.Scope) *apiError {
	return forbidden("this request needs the %s scope; the token has the %s scope", need, have).
		withReason(reasonInsufficientScope).
		withHint(fmt.Sprintf("Use a token with the %s scope. An administrator makes one with: sandpit token create NAME --scope %s", need, need))
}

// needAdmin returns nil when the principal of r has the admin scope, and
// the error for a scope that is too low otherwise.
func needAdmin(r *http.Request) *apiError { return needScope(r, tokens.ScopeAdmin) }

// needScope returns nil when the principal of r has the scope need, and
// the error for a scope that is too low otherwise. Use it for a request
// that needs a higher scope than its operation.
func needScope(r *http.Request, need tokens.Scope) *apiError {
	have := tokens.Scope(scopeOf(r))
	if have.Allows(need) {
		return nil
	}
	return insufficientScope(need, have)
}

// authLimiter counts the failed authentications of each source, and
// blocks a source for authBlock after authMaxFailures failures in
// authWindow. It is safe for concurrent use.
type authLimiter struct {
	now func() time.Time

	mu      sync.Mutex
	sources map[string]*authSourceState
}

// authSourceState is the state of one source.
type authSourceState struct {
	// fails are the times of the failures in the window, oldest first.
	fails        []time.Time
	blockedUntil time.Time
	last         time.Time
}

func newAuthLimiter(now func() time.Time) *authLimiter {
	if now == nil {
		now = time.Now
	}
	return &authLimiter{now: now, sources: map[string]*authSourceState{}}
}

// blocked tells if source is blocked now, and for how long.
func (l *authLimiter) blocked(source string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.sources[source]
	if st == nil {
		return 0, false
	}
	now := l.now()
	if now.Before(st.blockedUntil) {
		return st.blockedUntil.Sub(now), true
	}
	return 0, false
}

// fail records a failure of source. It returns true when the failure
// blocks the source.
func (l *authLimiter) fail(source string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	st := l.sources[source]
	if st == nil {
		l.pruneLocked(now)
		st = &authSourceState{}
		l.sources[source] = st
	}
	st.last = now
	if now.Before(st.blockedUntil) {
		return false
	}
	cut := 0
	for cut < len(st.fails) && now.Sub(st.fails[cut]) >= authWindow {
		cut++
	}
	st.fails = append(st.fails[:0], st.fails[cut:]...)
	st.fails = append(st.fails, now)
	if len(st.fails) < authMaxFailures {
		return false
	}
	st.fails = st.fails[:0]
	st.blockedUntil = now.Add(authBlock)
	return true
}

// pruneLocked keeps the number of sources below authMaxSources: it removes
// the sources with no recent failure and no block, then the oldest ones.
func (l *authLimiter) pruneLocked(now time.Time) {
	if len(l.sources) < authMaxSources {
		return
	}
	for k, st := range l.sources {
		if !now.Before(st.blockedUntil) && now.Sub(st.last) >= authWindow {
			delete(l.sources, k)
		}
	}
	for len(l.sources) >= authMaxSources {
		oldest := ""
		var t time.Time
		for k, st := range l.sources {
			if oldest == "" || st.last.Before(t) {
				oldest, t = k, st.last
			}
		}
		delete(l.sources, oldest)
	}
}

// activeRequests are the requests that run with each token. A revoke of a
// token cancels them. It is safe for concurrent use.
type activeRequests struct {
	mu      sync.Mutex
	byToken map[string]map[*activeRequest]struct{}
}

// activeRequest is one request that runs with a token.
type activeRequest struct {
	set     *activeRequests
	tokenID string
	// ctx is the context of the request. Only the goroutine of the
	// request reads and changes it.
	ctx context.Context
	// cancel cancels ctx. It does not change after add, so that a revoke
	// on another goroutine can call it.
	cancel context.CancelFunc
	// stop releases the timer of setDeadline, or is nil. Only the
	// goroutine of the request uses it.
	stop context.CancelFunc
	once sync.Once
}

func newActiveRequests() *activeRequests {
	return &activeRequests{byToken: map[string]map[*activeRequest]struct{}{}}
}

// add records a request with the token tokenID. The context of the record
// is a child of parent; a revoke of the token cancels it.
func (a *activeRequests) add(parent context.Context, tokenID string) *activeRequest {
	ctx, cancel := context.WithCancel(parent)
	ar := &activeRequest{set: a, tokenID: tokenID, ctx: ctx, cancel: cancel}
	a.mu.Lock()
	m := a.byToken[tokenID]
	if m == nil {
		m = map[*activeRequest]struct{}{}
		a.byToken[tokenID] = m
	}
	m[ar] = struct{}{}
	a.mu.Unlock()
	return ar
}

// setDeadline makes the context of the request end at t, when the token
// expires. Only the goroutine of the request calls it. It does not change
// cancel: a revoke can call cancel at the same time, and cancel also ends
// the new context, which is a child of the old one.
func (ar *activeRequest) setDeadline(t time.Time) {
	ctx, stop := context.WithDeadline(ar.ctx, t)
	if prev := ar.stop; prev != nil {
		ar.stop = func() { stop(); prev() }
	} else {
		ar.stop = stop
	}
	ar.ctx = ctx
}

// done removes the record and releases its context.
func (ar *activeRequest) done() {
	ar.once.Do(func() {
		a := ar.set
		a.mu.Lock()
		if m := a.byToken[ar.tokenID]; m != nil {
			delete(m, ar)
			if len(m) == 0 {
				delete(a.byToken, ar.tokenID)
			}
		}
		a.mu.Unlock()
		ar.cancel()
		if ar.stop != nil {
			ar.stop()
		}
	})
}

// cancel cancels the requests with the token tokenID, except the request
// except (which can be nil). It returns the number of cancelled requests.
func (a *activeRequests) cancel(tokenID string, except *activeRequest) int {
	a.mu.Lock()
	var list []*activeRequest
	for ar := range a.byToken[tokenID] {
		if ar != except {
			list = append(list, ar)
		}
	}
	a.mu.Unlock()
	for _, ar := range list {
		ar.cancel()
	}
	return len(list)
}

// count returns the number of requests with the token tokenID, for tests.
func (a *activeRequests) count(tokenID string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.byToken[tokenID])
}
