package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/api/spec"
)

// tokenHarness is a harness with a token store, and test servers for the
// remote socket (TransportSSH), the TLS listener and the HTTP listener.
type tokenHarness struct {
	*harness
	store *tokens.Store
	clock *fakeClock
	ssh   *httptest.Server
	tls   *httptest.Server
	http  *httptest.Server
}

// fakeClock is a clock that tests move.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTokenHarness(t *testing.T, opts ...harnessOpt) *tokenHarness {
	t.Helper()
	clock := &fakeClock{now: time.Now().UTC()}
	store, err := tokens.Open("", clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	opts = append([]harnessOpt{func(o *Options) {
		o.Tokens = store
		o.DaemonID = "daemon-0001"
	}}, opts...)
	h := newHarness(t, opts...)
	th := &tokenHarness{harness: h, store: store, clock: clock}
	hnd := h.ts.Config.Handler
	th.ssh = httptest.NewUnstartedServer(hnd)
	th.ssh.Config.ConnContext = ConnContext(TransportSSH)
	th.ssh.Start()
	t.Cleanup(th.ssh.Close)
	th.tls = httptest.NewUnstartedServer(hnd)
	th.tls.TLS = &tls.Config{ClientAuth: tls.RequestClientCert, MinVersion: tls.VersionTLS13}
	th.tls.StartTLS()
	t.Cleanup(th.tls.Close)
	th.http = httptest.NewUnstartedServer(hnd)
	th.http.Config.ConnContext = ConnContext(TransportHTTP)
	th.http.Start()
	t.Cleanup(th.http.Close)
	return th
}

// token makes a token and returns its value.
func (th *tokenHarness) token(name string, scope tokens.Scope, roots ...string) (tokens.Token, string) {
	th.t.Helper()
	tok, value, err := th.store.Create(tokens.CreateOptions{Name: name, Scope: scope, Roots: roots})
	if err != nil {
		th.t.Fatal(err)
	}
	return tok, value
}

// answer is the answer of a request in the tests.
type answer struct {
	status int
	header http.Header
	body   []byte
}

func (a answer) apiError(t *testing.T) api.Error {
	t.Helper()
	var e api.Error
	if err := json.Unmarshal(a.body, &e); err != nil {
		t.Fatalf("decode the error %s: %v", a.body, err)
	}
	return e
}

// send sends a request to the server of transport with the token value
// (none when ""). body is JSON (any value), raw bytes or nil. A streaming
// answer is closed after the header.
func (th *tokenHarness) send(transport, method, path, token string, body any, hdr ...string) answer {
	th.t.Helper()
	return th.sendClient(transport, nil, method, path, token, body, hdr...)
}

func (th *tokenHarness) sendClient(transport string, client *http.Client, method, path, token string, body any, hdr ...string) answer {
	th.t.Helper()
	var base string
	switch transport {
	case TransportLocal:
		base = th.ts.URL
		if client == nil {
			client = th.ts.Client()
		}
	case TransportSSH:
		base = th.ssh.URL
		if client == nil {
			client = th.ssh.Client()
		}
	case TransportTLS:
		base = th.tls.URL
		if client == nil {
			client = th.tls.Client()
		}
	case TransportHTTP:
		base = th.http.URL
		if client == nil {
			client = th.http.Client()
		}
	default:
		th.t.Fatalf("unknown transport %q", transport)
	}
	var rd io.Reader
	isJSON := false
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		js, err := json.Marshal(b)
		if err != nil {
			th.t.Fatal(err)
		}
		rd = bytes.NewReader(js)
		isJSON = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		th.t.Fatal(err)
	}
	if isJSON {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Add(hdr[i], hdr[i+1])
	}
	resp, err := client.Do(req)
	if err != nil {
		th.t.Fatalf("%s %s over %s: %v", method, path, transport, err)
	}
	defer resp.Body.Close()
	a := answer{status: resp.StatusCode, header: resp.Header}
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "application/json") || ct == "application/octet-stream" {
		a.body, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			th.t.Fatalf("%s %s: read: %v", method, path, err)
		}
	}
	return a
}

// wrongSecretOf returns value with another secret of the same form.
func wrongSecretOf(value string) string {
	i := len(value) - 10
	c := byte('A')
	if value[i] == 'A' {
		c = 'B'
	}
	return value[:i] + string(c) + value[i+1:]
}

// resetForTest forgets the failed authentications.
func (l *authLimiter) resetForTest() {
	l.mu.Lock()
	clear(l.sources)
	l.mu.Unlock()
}

func TestParseBearer(t *testing.T) {
	long := "Bearer " + strings.Repeat("a", maxAuthHeader)
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"Bearer abc", "abc", true},
		{"bearer abc", "abc", true},
		{"BEARER abc", "abc", true},
		{"Bearer  abc", "abc", true},
		{"Bearer sandpit_abcdefghijklmnop_xyz-._~+/", "sandpit_abcdefghijklmnop_xyz-._~+/", true},
		{"Bearer abc==", "abc==", true},
		{"Bearer =abc", "", false},
		{"Bearer ab=c", "", false},
		{"Bearer ", "", false},
		{"Bearer", "", false},
		{"Basic abc", "", false},
		{"Bearerabc", "", false},
		{"Bearer abc def", "", false},
		{"Bearer abc\t", "", false},
		{"Bearer ab\x00c", "", false},
		{"Bearer abç", "", false},
		{long, "", false},
		{"", "", false},
	} {
		got, ok := parseBearer(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseBearer(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func FuzzBearer(f *testing.F) {
	for _, s := range []string{"Bearer abc", "bearer sandpit_abcdefghijklmnop_" + strings.Repeat("A", 43), "Bearer a==", "Basic x", "Bearer =", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, h string) {
		tok, ok := parseBearer(h)
		if !ok {
			if tok != "" {
				t.Fatalf("a refused header gave the token %q", tok)
			}
			return
		}
		if tok == "" || len(tok) > maxAuthHeader || tok[0] == '=' {
			t.Fatalf("bad token %q from %q", tok, h)
		}
		for i := 0; i < len(tok); i++ {
			c := tok[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~+/=", c) >= 0) {
				t.Fatalf("the token %q has the byte %q", tok, c)
			}
		}
		if again, ok := parseBearer("Bearer " + tok); !ok || again != tok {
			t.Fatalf("the token %q does not parse again", tok)
		}
	})
}

func TestCertTokenID(t *testing.T) {
	id := strings.Repeat("a", tokens.IDLength)
	mk := func(uris ...string) *x509.Certificate {
		c := &x509.Certificate{}
		for _, s := range uris {
			u, err := url.Parse(s)
			if err != nil {
				t.Fatal(err)
			}
			c.URIs = append(c.URIs, u)
		}
		return c
	}
	for _, tc := range []struct {
		name         string
		cert         *x509.Certificate
		id           string
		found, valid bool
	}{
		{"none", mk(), "", false, true},
		{"other scheme", mk("spiffe://x/y"), "", false, true},
		{"token", mk("sandpit:token:" + id), id, true, true},
		{"upper scheme", mk("SANDPIT:token:" + id), id, true, true},
		{"bad id", mk("sandpit:token:ABC"), "", true, false},
		{"short id", mk("sandpit:token:abc"), "", true, false},
		{"other kind", mk("sandpit:user:" + id), "", true, false},
		{"two", mk("sandpit:token:"+id, "sandpit:token:"+id), "", true, false},
	} {
		gotID, found, valid := certTokenID(tc.cert)
		if gotID != tc.id || found != tc.found || valid != tc.valid {
			t.Errorf("%s: certTokenID = %q, %v, %v; want %q, %v, %v", tc.name, gotID, found, valid, tc.id, tc.found, tc.valid)
		}
	}
}

func TestCleanSubject(t *testing.T) {
	if got := cleanSubject("CN=a\x00b\nc"); got != "CN=a?b?c" {
		t.Errorf("cleanSubject = %q", got)
	}
	if got := cleanSubject(strings.Repeat("é", maxCertSubject)); len(got) > maxCertSubject {
		t.Errorf("cleanSubject length %d", len(got))
	}
}

func TestConnContextUnknownTransport(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("ConnContext accepted an unknown transport")
		}
	}()
	ConnContext("udp")
}

func TestAuthLimiter(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	l := newAuthLimiter(clock.Now)
	for i := range authMaxFailures - 1 {
		if l.fail("ssh") {
			t.Fatalf("failure %d blocked the source", i+1)
		}
	}
	if _, blocked := l.blocked("ssh"); blocked {
		t.Fatal("blocked before the limit")
	}
	if !l.fail("ssh") {
		t.Fatal("the last failure did not block the source")
	}
	wait, blocked := l.blocked("ssh")
	if !blocked || wait != authBlock {
		t.Fatalf("blocked = %v, %v; want true, %v", wait, blocked, authBlock)
	}
	if _, blocked := l.blocked("tls:192.0.2.1"); blocked {
		t.Fatal("another source is blocked")
	}
	if l.fail("ssh") {
		t.Fatal("a failure during the block blocked again")
	}
	clock.Add(authBlock)
	if _, blocked := l.blocked("ssh"); blocked {
		t.Fatal("still blocked after the block time")
	}
	// Failures out of the window do not count.
	for range authMaxFailures - 1 {
		l.fail("tls:192.0.2.1")
	}
	clock.Add(authWindow)
	if l.fail("tls:192.0.2.1") {
		t.Fatal("old failures counted")
	}
	// The limiter keeps at most authMaxSources sources.
	for i := range authMaxSources + 10 {
		l.fail(fmt.Sprintf("tls:10.0.%d.%d", i/256, i%256))
	}
	l.mu.Lock()
	n := len(l.sources)
	l.mu.Unlock()
	if n > authMaxSources {
		t.Fatalf("the limiter keeps %d sources", n)
	}
}

func TestActiveRequests(t *testing.T) {
	a := newActiveRequests()
	r1 := a.add(context.Background(), "t1")
	r2 := a.add(context.Background(), "t1")
	r3 := a.add(context.Background(), "t2")
	if a.count("t1") != 2 || a.count("t2") != 1 {
		t.Fatalf("counts %d %d", a.count("t1"), a.count("t2"))
	}
	if n := a.cancel("t1", r2); n != 1 {
		t.Fatalf("cancelled %d", n)
	}
	if r1.ctx.Err() == nil || r2.ctx.Err() != nil || r3.ctx.Err() != nil {
		t.Fatal("cancel cancelled the wrong requests")
	}
	r1.done()
	r1.done()
	r2.done()
	if a.count("t1") != 0 || r2.ctx.Err() == nil {
		t.Fatal("done did not remove the requests")
	}
	r3.setDeadline(time.Now().Add(-time.Second))
	if r3.ctx.Err() == nil {
		t.Fatal("the deadline did not end the context")
	}
	r3.done()
	if a.count("t2") != 0 {
		t.Fatal("done did not remove the request")
	}
	// A revoke can come while the request sets the deadline of its token
	// (go test -race), and it also ends the context with the deadline.
	for range 50 {
		r := a.add(context.Background(), "t3")
		cancelled := make(chan struct{})
		go func() {
			a.cancel("t3", nil)
			close(cancelled)
		}()
		r.setDeadline(time.Now().Add(time.Hour))
		<-cancelled
		if r.ctx.Err() == nil {
			t.Fatal("the revoke did not end the context with the deadline")
		}
		r.done()
	}
}

// pathFor fills the parameters of a spec path.
func pathFor(p string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			b.WriteString(p)
			return b.String()
		}
		j := strings.IndexByte(p[i:], '}')
		b.WriteString(p[:i])
		b.WriteString("x0")
		p = p[i+j+1:]
	}
}

// TestOperationScopes sends each operation of the spec over each transport
// with no token and with a token of each scope. A scope that is too low
// gives 403 insufficient_scope, a missing token on a remote transport
// gives 401, and an allowed request gets past authorize. A new operation
// joins the test.
func TestOperationScopes(t *testing.T) {
	th := newTokenHarness(t)
	th.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	values := map[tokens.Scope]string{}
	for _, sc := range []tokens.Scope{tokens.ScopeRead, tokens.ScopeRun, tokens.ScopeAdmin} {
		_, values[sc] = th.token("t-"+string(sc), sc)
	}
	doc, err := spec.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	type route struct {
		method, path, pattern string
		need                  tokens.Scope
	}
	var routes []route
	for p, item := range doc.Paths.Map() {
		for m, op := range item.Operations() {
			need, err := tokens.ParseScope(fmt.Sprint(op.Extensions[scopeExtension]))
			if err != nil {
				t.Errorf("%s %s: no valid scope", m, p)
				continue
			}
			path := pathFor(p)
			switch p {
			case "/v1/templates/import":
				path += "?format=docker-archive&tag=my-template:1"
			case "/v1/system/profile":
				path += "?kind=heap" // A CPU profile takes 30 seconds.
			}
			routes = append(routes, route{m, path, m + " " + p, need})
		}
	}
	slices.SortFunc(routes, func(a, b route) int { return strings.Compare(a.pattern, b.pattern) })
	if len(routes) < 50 {
		t.Fatalf("only %d operations in the spec", len(routes))
	}
	for _, rt := range routes {
		for _, tr := range []string{TransportLocal, TransportSSH, TransportTLS} {
			th.srv.limiter.resetForTest()
			a := th.send(tr, rt.method, rt.path, "", nil)
			if tr == TransportLocal {
				if a.status == http.StatusUnauthorized || a.status == http.StatusForbidden {
					t.Errorf("%s over %s with no token: status %d %s", rt.pattern, tr, a.status, a.body)
				}
			} else {
				e := a.apiError(t)
				if a.status != http.StatusUnauthorized || e.Code != "unauthenticated" || e.Message != "this connection needs an API token" ||
					a.header.Get("WWW-Authenticate") != `Bearer realm="sandpit"` {
					t.Errorf("%s over %s with no token: status %d %+v", rt.pattern, tr, a.status, e)
				}
			}
			for _, sc := range []tokens.Scope{tokens.ScopeRead, tokens.ScopeRun, tokens.ScopeAdmin} {
				a := th.send(tr, rt.method, rt.path, values[sc], nil)
				if sc.Allows(rt.need) {
					if a.status == http.StatusUnauthorized {
						t.Errorf("%s over %s with %s: status 401 %s", rt.pattern, tr, sc, a.body)
					}
					if a.status == http.StatusForbidden {
						if e := a.apiError(t); deref(e.Reason) == reasonInsufficientScope {
							t.Errorf("%s over %s with %s: %+v", rt.pattern, tr, sc, e)
						}
					}
					continue
				}
				e := a.apiError(t)
				want := fmt.Sprintf("this request needs the %s scope; the token has the %s scope", rt.need, sc)
				if a.status != http.StatusForbidden || e.Code != "forbidden" || deref(e.Reason) != reasonInsufficientScope || e.Message != want || e.Hint == nil {
					t.Errorf("%s over %s with %s: status %d %+v, want 403 %q", rt.pattern, tr, sc, a.status, e, want)
				}
			}
		}
	}
}

func TestUnauthenticatedAnswers(t *testing.T) {
	th := newTokenHarness(t)
	tok, value := th.token("laptop", tokens.ScopeRun)
	expired, expiredValue, err := th.store.Create(tokens.CreateOptions{Name: "old", Scope: tokens.ScopeRead, ExpiresIn: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	_, revokedValue := th.token("gone", tokens.ScopeAdmin)
	if _, err := th.store.Revoke("gone"); err != nil {
		t.Fatal(err)
	}
	th.clock.Add(2 * time.Hour)
	wrongSecret := wrongSecretOf(value)
	unknown := tokens.Prefix + strings.Repeat("a", tokens.IDLength) + "_" + strings.Repeat("A", tokens.SecretLength)
	for _, tc := range []struct {
		name, transport string
		hdr             []string
		message         string
	}{
		{"no token", TransportSSH, nil, "this connection needs an API token"},
		{"no token tls", TransportTLS, nil, "this connection needs an API token"},
		{"basic", TransportSSH, []string{"Authorization", "Basic dXNlcjpwYXNz"}, "the Authorization header must be Bearer and a Sandpit token"},
		{"basic local", TransportLocal, []string{"Authorization", "Basic dXNlcjpwYXNz"}, "the Authorization header must be Bearer and a Sandpit token"},
		{"not a token", TransportLocal, []string{"Authorization", "Bearer notatoken"}, "the token is not valid or revoked"},
		{"unknown", TransportSSH, []string{"Authorization", "Bearer " + unknown}, "the token is not valid or revoked"},
		{"wrong secret", TransportSSH, []string{"Authorization", "Bearer " + wrongSecret}, "the token is not valid or revoked"},
		{"revoked", TransportLocal, []string{"Authorization", "Bearer " + revokedValue}, "the token is not valid or revoked"},
		{"expired", TransportSSH, []string{"Authorization", "Bearer " + expiredValue}, fmt.Sprintf("the token %s (old) expired", expired.ID)},
		{"two headers", TransportSSH, []string{"Authorization", "Bearer " + value, "Authorization", "Bearer " + value}, "the request has more than one Authorization header"},
	} {
		th.srv.limiter.resetForTest()
		a := th.send(tc.transport, "GET", "/v1/system/health", "", nil, tc.hdr...)
		e := a.apiError(t)
		if a.status != http.StatusUnauthorized || e.Code != "unauthenticated" || e.Message != tc.message || e.Reason != nil {
			t.Errorf("%s: status %d %+v, want 401 %q", tc.name, a.status, e, tc.message)
		}
		if a.header.Get("WWW-Authenticate") != `Bearer realm="sandpit"` {
			t.Errorf("%s: WWW-Authenticate %q", tc.name, a.header.Get("WWW-Authenticate"))
		}
		for _, secret := range []string{value, wrongSecret, revokedValue, expiredValue, "dXNlcjpwYXNz"} {
			if bytes.Contains(a.body, []byte(secret)) {
				t.Errorf("%s: the answer holds a token value", tc.name)
			}
		}
	}
	logs := th.logs.String()
	for _, secret := range []string{value, wrongSecret, revokedValue, expiredValue, unknown, "dXNlcjpwYXNz", "notatoken"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds the value %q", secret)
		}
	}
	if !strings.Contains(logs, "refused an API request: authentication failed") || !strings.Contains(logs, tok.ID) {
		t.Errorf("no log line for the failed authentication: %s", logs)
	}
	// The good token works on each transport.
	for _, tr := range []string{TransportLocal, TransportSSH, TransportTLS} {
		if a := th.send(tr, "GET", "/v1/system/health", value, nil); a.status != http.StatusOK {
			t.Errorf("good token over %s: status %d %s", tr, a.status, a.body)
		}
	}
}

func TestForbiddenAnswer(t *testing.T) {
	th := newTokenHarness(t)
	_, value := th.token("ci", tokens.ScopeRun)
	a := th.send(TransportSSH, "PUT", "/v1/policy", value, map[string]any{"rules": []any{}})
	e := a.apiError(t)
	want := api.Error{
		Code:    "forbidden",
		Message: "this request needs the admin scope; the token has the run scope",
		Hint:    ptr("Use a token with the admin scope. An administrator makes one with: sandpit token create NAME --scope admin"),
		Reason:  ptr(reasonInsufficientScope),
	}
	if a.status != http.StatusForbidden || e.Code != want.Code || e.Message != want.Message || deref(e.Hint) != deref(want.Hint) || deref(e.Reason) != deref(want.Reason) {
		t.Errorf("status %d %+v, want 403 %+v", a.status, e, want)
	}
	if a.header.Get("WWW-Authenticate") != "" {
		t.Error("a 403 answer has WWW-Authenticate")
	}
}

func TestAuthBlocksSource(t *testing.T) {
	th := newTokenHarness(t)
	ch, unsubscribe := th.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer unsubscribe()
	for i := range authMaxFailures {
		if a := th.send(TransportSSH, "GET", "/v1/system/health", "bad-token", nil); a.status != http.StatusUnauthorized {
			t.Fatalf("failure %d: status %d", i+1, a.status)
		}
	}
	_, value := th.token("ok", tokens.ScopeRead)
	a := th.send(TransportSSH, "GET", "/v1/system/health", value, nil)
	if e := a.apiError(t); a.status != http.StatusServiceUnavailable || e.Code != "unavailable" || a.header.Get("Retry-After") != "30" {
		t.Errorf("blocked source: status %d %+v Retry-After %q", a.status, e, a.header.Get("Retry-After"))
	}
	select {
	case e := <-ch:
		al, ok := e.Data.(events.Alert)
		if !ok || al.Kind != events.AlertAuthBlocked || al.Details["transport"] != TransportSSH {
			t.Errorf("alert %+v", e.Data)
		}
	case <-time.After(5 * time.Second):
		t.Error("no auth-blocked alert")
	}
	// The TLS listener and the local socket are other sources.
	if a := th.send(TransportTLS, "GET", "/v1/system/health", value, nil); a.status != http.StatusOK {
		t.Errorf("TLS: status %d", a.status)
	}
	for range authMaxFailures + 5 {
		th.send(TransportLocal, "GET", "/v1/system/health", "bad-token", nil)
	}
	if a := th.send(TransportLocal, "GET", "/v1/system/health", "", nil); a.status != http.StatusOK {
		t.Errorf("local: status %d", a.status)
	}
}

// All clients of the HTTP listener have the address of this computer, so bad
// tokens of one client must not stop another client with a valid token.
func TestAuthBlockHTTPKeepsValidTokens(t *testing.T) {
	th := newTokenHarness(t)
	alerts, unsubscribe := th.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer unsubscribe()
	refused, unsubscribeTokens := th.bus.Subscribe(events.Filter{Types: []string{events.TypeToken}})
	defer unsubscribeTokens()
	const path = "/v1/system/health"
	_, value := th.token("ok", tokens.ScopeRead)
	for i := range authMaxFailures {
		if a := th.send(TransportHTTP, "GET", path, "bad-token", nil); a.status != http.StatusUnauthorized {
			t.Fatalf("failure %d: status %d", i+1, a.status)
		}
	}
	// The block stops each request with no valid token.
	for _, bad := range []string{"", "bad-token", wrongSecretOf(value)} {
		a := th.send(TransportHTTP, "GET", path, bad, nil)
		if e := a.apiError(t); a.status != http.StatusServiceUnavailable || e.Code != "unavailable" || a.header.Get("Retry-After") != "30" {
			t.Errorf("blocked source: status %d %+v Retry-After %q", a.status, e, a.header.Get("Retry-After"))
		}
	}
	if a := th.send(TransportHTTP, "GET", path, value, nil); a.status != http.StatusOK {
		t.Errorf("a valid token during the block: status %d %s", a.status, a.body)
	}
	select {
	case e := <-alerts:
		al, ok := e.Data.(events.Alert)
		if !ok || al.Kind != events.AlertAuthBlocked || al.Details["transport"] != TransportHTTP || al.Details["source"] != "http" {
			t.Errorf("alert %+v", e.Data)
		}
	case <-time.After(5 * time.Second):
		t.Error("no auth-blocked alert")
	}
	// A request that the block stops makes no event and no log line.
	n := 0
	for len(refused) > 0 {
		<-refused
		n++
	}
	if n != authMaxFailures {
		t.Errorf("%d token events, want %d", n, authMaxFailures)
	}
	if got := strings.Count(th.logs.String(), "refused an API request: authentication failed"); got != authMaxFailures {
		t.Errorf("%d log lines, want %d", got, authMaxFailures)
	}
	// A token that the daemon revoked does not work during the block.
	if a := th.send(TransportLocal, "DELETE", "/v1/tokens/ok", "", nil); a.status != http.StatusNoContent {
		t.Fatalf("revoke: status %d", a.status)
	}
	if a := th.send(TransportHTTP, "GET", path, value, nil); a.status != http.StatusServiceUnavailable {
		t.Errorf("a revoked token during the block: status %d", a.status)
	}
}

// A program with no token must not fill the log: the log has no line at the
// info level for a request that the limiter refuses. A web page with no token
// counts as a failed authentication.
func TestAuthBlockLimitsLog(t *testing.T) {
	th := newTokenHarness(t)
	const more = 30
	for i := range authMaxFailures + more {
		want := http.StatusUnauthorized
		if i >= authMaxFailures {
			want = http.StatusServiceUnavailable
		}
		if a := th.send(TransportHTTP, "GET", "/v1/system/health", "", nil, "Origin", "https://evil.example"); a.status != want {
			t.Fatalf("request %d: status %d, want %d", i+1, a.status, want)
		}
	}
	n := 0
	for line := range strings.Lines(th.logs.String()) {
		if !strings.Contains(line, `"level":"DEBUG"`) {
			n++
		}
	}
	// Two lines for each failure, and one line for the block.
	if want := 2*authMaxFailures + 1; n != want {
		t.Errorf("%d log lines above the debug level, want %d", n, want)
	}
}

func TestHTTPTransportNeedsToken(t *testing.T) {
	th := newTokenHarness(t)
	if a := th.send(TransportHTTP, "GET", "/v1/system/info", "", nil); a.status != http.StatusUnauthorized {
		t.Errorf("no token: status %d", a.status)
	}
	tok, value := th.token("laptop", tokens.ScopeAdmin)
	a := th.send(TransportHTTP, "GET", "/v1/system/info", value, nil)
	var info api.SystemInfo
	if err := json.Unmarshal(a.body, &info); err != nil {
		t.Fatal(err)
	}
	if c := info.Client; c == nil || c.Scope != "admin" || c.Transport != api.ClientAccessTransportHTTP || deref(c.TokenId) != tok.ID {
		t.Errorf("client %+v", info.Client)
	}
	// The scope of the token decides, and headers of a proxy change nothing.
	_, read := th.token("reader", tokens.ScopeRead)
	if a := th.send(TransportHTTP, "GET", "/v1/tokens", read, nil, "X-Forwarded-For", "127.0.0.1", "Cf-Access-Authenticated-User-Email", "me@example.com"); a.status != http.StatusForbidden {
		t.Errorf("tokens with the read scope: status %d", a.status)
	}
	if a := th.send(TransportHTTP, "GET", "/v1/tokens", value, nil); a.status != http.StatusOK {
		t.Errorf("tokens with the admin scope: status %d", a.status)
	}
	if a := th.send(TransportHTTP, "GET", "/v1/system/info", value, nil, "Origin", "https://evil.example"); a.status != http.StatusForbidden {
		t.Errorf("a web page: status %d", a.status)
	}
	// Each request on the listener is in the log at the info level.
	if !strings.Contains(th.logs.String(), `"transport":"http"`) || strings.Contains(th.logs.String(), value) {
		t.Error("the log has no line for the HTTP listener, or it has the token value")
	}
}

func TestTokenEvents(t *testing.T) {
	th := newTokenHarness(t)
	ch, unsubscribe := th.bus.Subscribe(events.Filter{Types: []string{events.TypeToken}})
	defer unsubscribe()
	all, unsubscribeAll := th.bus.Subscribe(events.Filter{})
	defer unsubscribeAll()
	next := func() events.TokenEvent {
		t.Helper()
		select {
		case e := <-ch:
			te, ok := e.Data.(events.TokenEvent)
			if !ok {
				t.Fatalf("event data %T", e.Data)
			}
			return te
		case <-time.After(5 * time.Second):
			t.Fatal("no token event")
			return events.TokenEvent{}
		}
	}
	var created api.TokenCreated
	th.expect(http.StatusCreated, "POST", "/v1/tokens", map[string]any{"name": "ci", "scope": "run"}, &created)
	if e := next(); e != (events.TokenEvent{Action: events.TokenCreated, ID: created.Token.Id, Name: "ci", Scope: "run", Transport: TransportLocal}) {
		t.Errorf("created event %+v", e)
	}
	th.srv.limiter.resetForTest()
	th.send(TransportSSH, "GET", "/v1/system/health", wrongSecretOf(created.Value), nil)
	if e := next(); e != (events.TokenEvent{Action: events.TokenRefused, ID: created.Token.Id, Name: "ci", Scope: "run", Transport: TransportSSH}) {
		t.Errorf("refused event for a known ID %+v", e)
	}
	th.send(TransportTLS, "GET", "/v1/system/health", "", nil)
	if e := next(); e != (events.TokenEvent{Action: events.TokenRefused, Transport: TransportTLS}) {
		t.Errorf("refused event with no token %+v", e)
	}
	_, admin := th.token("admin", tokens.ScopeAdmin)
	if a := th.send(TransportSSH, "DELETE", "/v1/tokens/ci", admin, nil); a.status != http.StatusNoContent {
		t.Fatalf("revoke: status %d %s", a.status, a.body)
	}
	if e := next(); e != (events.TokenEvent{Action: events.TokenRevoked, ID: created.Token.Id, Name: "ci", Scope: "run", Transport: TransportSSH}) {
		t.Errorf("revoked event %+v", e)
	}
	// No event and no log line has the value.
	for n := 0; ; n++ {
		var e events.Event
		select {
		case e = <-all:
		default:
		}
		if e.Type == "" {
			if n < 4 {
				t.Errorf("only %d events", n)
			}
			break
		}
		b, _ := json.Marshal(e)
		if bytes.Contains(b, []byte(created.Value)) || bytes.Contains(b, []byte(admin)) {
			t.Errorf("event %s holds a token value", b)
		}
	}
	if strings.Contains(th.logs.String(), created.Value) || strings.Contains(th.logs.String(), admin) {
		t.Error("the log holds a token value")
	}
}

func TestIdempotencyPerPrincipal(t *testing.T) {
	th := newTokenHarness(t)
	th.withFakeManager()
	_, a := th.token("a", tokens.ScopeRun)
	_, b := th.token("b", tokens.ScopeRun)
	body := map[string]any{"agent": "claude", "mode": "mountless"}
	create := func(transport, token string) (string, bool) {
		t.Helper()
		ans := th.send(transport, "POST", "/v1/sandboxes", token, body, "Idempotency-Key", "same-key")
		if ans.status != http.StatusAccepted {
			t.Fatalf("create: status %d %s", ans.status, ans.body)
		}
		var op api.Operation
		if err := json.Unmarshal(ans.body, &op); err != nil {
			t.Fatal(err)
		}
		return op.Id, ans.header.Get("Idempotent-Replayed") == "true"
	}
	opA, replayed := create(TransportSSH, a)
	if replayed {
		t.Fatal("the first request was a replay")
	}
	opB, replayed := create(TransportSSH, b)
	if replayed || opB == opA {
		t.Errorf("the token b got the answer of the token a: %s %s", opA, opB)
	}
	opLocal, replayed := create(TransportLocal, "")
	if replayed || opLocal == opA || opLocal == opB {
		t.Errorf("the local caller got a kept answer of a token")
	}
	again, replayed := create(TransportTLS, a)
	if !replayed || again != opA {
		t.Errorf("the token a did not get its answer again: %s %v", again, replayed)
	}
	// A bad token gets 401 before the cache.
	th.srv.limiter.resetForTest()
	ans := th.send(TransportSSH, "POST", "/v1/sandboxes", a+"x", body, "Idempotency-Key", "same-key")
	if ans.status != http.StatusUnauthorized || ans.header.Get("Idempotent-Replayed") != "" {
		t.Errorf("bad token: status %d %v", ans.status, ans.header)
	}
	ans = th.send(TransportLocal, "POST", "/v1/sandboxes", "bad", body, "Idempotency-Key", "same-key")
	if ans.status != http.StatusUnauthorized || ans.header.Get("Idempotent-Replayed") != "" {
		t.Errorf("bad token on the local socket: status %d %v", ans.status, ans.header)
	}
}

func TestCreateTokenNotKept(t *testing.T) {
	th := newTokenHarness(t)
	var created api.TokenCreated
	th.expect(http.StatusCreated, "POST", "/v1/tokens", map[string]any{"name": "ci", "scope": "read"}, &created, "Idempotency-Key", "k1")
	if created.Value == "" || created.Token.Name != "ci" {
		t.Fatalf("created %+v", created.Token)
	}
	e := th.expectError(http.StatusConflict, "conflict", "POST", "/v1/tokens", map[string]any{"name": "ci", "scope": "read"}, "Idempotency-Key", "k1")
	if e.Message != "the token was made; list the tokens" {
		t.Errorf("repeat %+v", e)
	}
	th.srv.idem.mu.Lock()
	for _, entry := range th.srv.idem.entries {
		if len(entry.body) != 0 || entry.status != idemSecretMarker {
			t.Errorf("the cache keeps %d %q", entry.status, entry.body)
		}
	}
	th.srv.idem.mu.Unlock()
	if n := strings.Count(string(th.allBodies()), created.Value); n != 1 {
		t.Errorf("the value came %d times", n)
	}
	// An error answer is not kept: the caller can correct the request.
	th.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/tokens", map[string]any{"name": "ci2", "scope": "root"}, "Idempotency-Key", "k2")
	th.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/tokens", map[string]any{"name": "ci2", "scope": "root"}, "Idempotency-Key", "k2")
}

func TestStreamRoutesSkipCache(t *testing.T) {
	th := newTokenHarness(t)
	th.withFakeManager()
	big := bytes.Repeat([]byte("x"), maxJSONBody+1)
	for range 2 {
		resp, b := th.do("POST", "/v1/templates/import?format=docker-archive", big, "Idempotency-Key", "tar-1", "Content-Type", "application/x-tar")
		if resp.StatusCode == http.StatusRequestEntityTooLarge || resp.Header.Get("Idempotent-Replayed") != "" {
			t.Errorf("import: status %d %s", resp.StatusCode, b)
		}
	}
	if n := th.srv.idem.len(); n != 0 {
		t.Errorf("the cache has %d keys", n)
	}
}

func TestRevokeStopsRequests(t *testing.T) {
	th := newTokenHarness(t)
	tok, value := th.token("viewer", tokens.ScopeRead)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", th.ssh.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+value)
	resp, err := th.ssh.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events: status %d", resp.StatusCode)
	}
	deadline := time.Now().Add(5 * time.Second)
	for th.srv.active.count(tok.ID) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the stream is not an active request")
		}
		time.Sleep(10 * time.Millisecond)
	}
	th.expect(http.StatusNoContent, "DELETE", "/v1/tokens/"+tok.ID, nil, nil)
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, resp.Body)
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the revoke did not end the stream")
	}
	th.srv.limiter.resetForTest()
	if a := th.send(TransportSSH, "GET", "/v1/system/health", value, nil); a.status != http.StatusUnauthorized {
		t.Errorf("revoked token: status %d", a.status)
	}
	// A token can revoke itself, and gets its answer.
	self, selfValue := th.token("self", tokens.ScopeAdmin)
	if a := th.send(TransportSSH, "DELETE", "/v1/tokens/"+self.ID, selfValue, nil); a.status != http.StatusNoContent {
		t.Errorf("self revoke: status %d %s", a.status, a.body)
	}
	if n := th.srv.active.count(self.ID); n != 0 {
		t.Errorf("%d active requests after the end", n)
	}
}

// clientCert makes a client certificate with the URI SANs uris.
func clientCert(t *testing.T, uris ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "laptop"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	for _, s := range uris {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		tmpl.URIs = append(tmpl.URIs, u)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestTLSCertificateBinding(t *testing.T) {
	th := newTokenHarness(t)
	a, aValue := th.token("a", tokens.ScopeRun)
	_, bValue := th.token("b", tokens.ScopeRun)
	clientWith := func(cert tls.Certificate) *http.Client {
		c := th.tls.Client()
		tr := c.Transport.(*http.Transport).Clone()
		tr.TLSClientConfig.Certificates = []tls.Certificate{cert}
		return &http.Client{Transport: tr}
	}
	bound := clientWith(clientCert(t, "sandpit:token:"+a.ID))
	var info api.SystemInfo
	ans := th.sendClient(TransportTLS, bound, "GET", "/v1/system/info", aValue, nil)
	if ans.status != http.StatusOK {
		t.Fatalf("bound token: status %d %s", ans.status, ans.body)
	}
	if err := json.Unmarshal(ans.body, &info); err != nil {
		t.Fatal(err)
	}
	c := info.Client
	if c == nil || c.Transport != api.ClientAccessTransport(TransportTLS) || c.Scope != "run" || deref(c.TokenId) != a.ID ||
		deref(c.TokenName) != "a" || deref(c.CertificateSubject) != "CN=laptop" || deref(info.DaemonId) != "daemon-0001" {
		t.Errorf("client %+v", c)
	}
	ans = th.sendClient(TransportTLS, bound, "GET", "/v1/system/health", bValue, nil)
	if e := ans.apiError(t); ans.status != http.StatusUnauthorized || e.Message != "the token does not belong to the client certificate" {
		t.Errorf("other token: status %d %+v", ans.status, e)
	}
	free := clientWith(clientCert(t))
	if ans := th.sendClient(TransportTLS, free, "GET", "/v1/system/health", bValue, nil); ans.status != http.StatusOK {
		t.Errorf("certificate with no token: status %d", ans.status)
	}
	bad := clientWith(clientCert(t, "sandpit:token:NOT-AN-ID"))
	if ans := th.sendClient(TransportTLS, bad, "GET", "/v1/system/health", aValue, nil); ans.status != http.StatusUnauthorized {
		t.Errorf("bad certificate: status %d", ans.status)
	}
}

func TestRemoteRequestLog(t *testing.T) {
	th := newTokenHarness(t)
	tok, value := th.token("ci", tokens.ScopeRead)
	if a := th.send(TransportSSH, "GET", "/v1/sandboxes/x0", value, nil); a.status == http.StatusUnauthorized {
		t.Fatalf("status %d", a.status)
	}
	logs := th.logs.String()
	var found bool
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, `"msg":"remote api request"`) {
			continue
		}
		found = true
		for _, want := range []string{`"level":"INFO"`, `"transport":"ssh"`, `"token_id":"` + tok.ID + `"`, `"token_name":"ci"`, `"pattern":"GET /v1/sandboxes/{id}"`} {
			if !strings.Contains(line, want) {
				t.Errorf("the log line %s has no %s", line, want)
			}
		}
	}
	if !found {
		t.Errorf("no remote request log line: %s", logs)
	}
	if strings.Contains(logs, value) {
		t.Error("the log holds the token value")
	}
}

func TestSystemInfoClient(t *testing.T) {
	th := newTokenHarness(t)
	tok, value := th.token("ci", tokens.ScopeRun)
	var info api.SystemInfo
	th.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if deref(info.DaemonId) != "daemon-0001" || info.Client == nil ||
		*info.Client != (api.ClientAccess{Scope: "admin", Transport: api.ClientAccessTransport(TransportLocal)}) {
		t.Errorf("local info %v %+v", info.DaemonId, info.Client)
	}
	a := th.send(TransportSSH, "GET", "/v1/system/info", value, nil)
	if err := json.Unmarshal(a.body, &info); err != nil {
		t.Fatal(err)
	}
	c := info.Client
	if c == nil || c.Scope != "run" || c.Transport != api.ClientAccessTransport(TransportSSH) || deref(c.TokenId) != tok.ID ||
		deref(c.TokenName) != "ci" || c.CertificateSubject != nil {
		t.Errorf("ssh client %+v", c)
	}
	// A token on the local socket has the scope of the token.
	a = th.send(TransportLocal, "GET", "/v1/system/info", value, nil)
	if err := json.Unmarshal(a.body, &info); err != nil {
		t.Fatal(err)
	}
	if info.Client == nil || info.Client.Scope != "run" || info.Client.Transport != api.ClientAccessTransport(TransportLocal) {
		t.Errorf("local token client %+v", info.Client)
	}
}

func TestNoTokenStore(t *testing.T) {
	h := newHarness(t)
	ts := httptest.NewUnstartedServer(h.ts.Config.Handler)
	ts.Config.ConnContext = ConnContext(TransportSSH)
	ts.Start()
	defer ts.Close()
	req, _ := http.NewRequest("GET", ts.URL+"/v1/system/health", nil)
	req.Header.Set("Authorization", "Bearer "+tokens.Prefix+strings.Repeat("a", tokens.IDLength)+"_"+strings.Repeat("A", tokens.SecretLength))
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d", resp.StatusCode)
	}
	// The local socket with no token still works.
	h.expect(http.StatusOK, "GET", "/v1/system/health", nil, nil)
	for _, rt := range [][2]string{{"GET", "/v1/tokens"}, {"DELETE", "/v1/tokens/x"}} {
		h.expectError(http.StatusServiceUnavailable, "unavailable", rt[0], rt[1], nil)
	}
	h.expectError(http.StatusServiceUnavailable, "unavailable", "POST", "/v1/tokens", map[string]any{"name": "a", "scope": "read"})
}
