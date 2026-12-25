package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// fakeTokenServer is a token endpoint that refreshes records. It rotates
// the refresh token at each refresh and refuses an old one with
// invalid_grant, as a provider with refresh token rotation does.
type fakeTokenServer struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// valid is the refresh token that the server takes now.
	valid string
	// seen are the refresh tokens of the requests, in order.
	seen []string
	// gen counts the refreshes that worked.
	gen int
	// expiresIn is the lifetime of a new access token.
	expiresIn int64
	// status, when not zero, is the answer to each request, with body.
	status int
	body   string
	// rotate makes a new refresh token at each refresh.
	rotate bool

	calls atomic.Int32
	// block, when not nil, makes each request wait until it is closed.
	block chan struct{}
	// started gets a value when a request arrives.
	started chan struct{}
}

func newFakeTokenServer(t *testing.T, refresh string) *fakeTokenServer {
	t.Helper()
	f := &fakeTokenServer{t: t, valid: refresh, expiresIn: 3600, rotate: true, started: make(chan struct{}, 1000)}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTokenServer) serve(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	f.started <- struct{}{}
	if f.block != nil {
		<-f.block
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, MaxTokenRequest))
	req, err := ParseTokenRequest(r.Header.Get("Content-Type"), body)
	if err != nil || r.Method != http.MethodPost || req.GrantType != GrantRefreshToken {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError("invalid_request", "bad request"))
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, req.RefreshToken)
	w.Header().Set("Content-Type", "application/json")
	if f.status != 0 {
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, f.body)
		return
	}
	if req.RefreshToken != f.valid {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError("invalid_grant", "refresh token "+req.RefreshToken+" is not valid"))
		return
	}
	f.gen++
	out := map[string]any{
		"access_token": fmt.Sprintf("sk-ant-oat01-NEWACCESS%04dXXXXXXXXXXXX", f.gen),
		"token_type":   "Bearer",
		"expires_in":   f.expiresIn,
		"scope":        "user:inference user:profile",
	}
	if f.rotate {
		f.valid = fmt.Sprintf("sk-ant-ort01-NEWREFRESH%04dXXXXXXXXXXX", f.gen)
		out["refresh_token"] = f.valid
	}
	_ = json.NewEncoder(w).Encode(out)
}

// provider returns the built-in anthropic provider with the token URL of
// the fake server.
func (f *fakeTokenServer) provider() Provider {
	p, ok := LookupProvider(ProviderAnthropic)
	if !ok {
		f.t.Fatal("no anthropic provider")
	}
	p.TokenURLs = []string{f.srv.URL + "/v1/oauth/token"}
	return p
}

// fakeClock is a clock for tests.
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

// logBuffer is a slog handler target that tests can read.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type refreshFixture struct {
	srv   *fakeTokenServer
	store secrets.Store
	clock *fakeClock
	bus   *events.Bus
	logs  *logBuffer
	ref   *Refresher
}

// newRefreshFixture stores an anthropic record that expires in expiresIn
// in the global scope, and returns a Refresher for it.
func newRefreshFixture(t *testing.T, expiresIn time.Duration) *refreshFixture {
	t.Helper()
	fx := &refreshFixture{
		srv:   newFakeTokenServer(t, testRefresh),
		store: secrets.NewMemory(),
		clock: &fakeClock{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)},
		bus:   events.NewBus(64),
		logs:  &logBuffer{},
	}
	tok := sampleToken()
	tok.ExpiresAt = fx.clock.Now().Add(expiresIn)
	b, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.store.Set(secrets.ScopeGlobal, "anthropic", b); err != nil {
		t.Fatal(err)
	}
	fx.ref, err = NewRefresher(RefresherOptions{
		Store:     fx.store,
		Providers: ProviderList{fx.srv.provider()},
		Bus:       fx.bus,
		Logger:    slog.New(slog.NewTextHandler(fx.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:       fx.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return fx
}

func (fx *refreshFixture) stored(t *testing.T, scope string) Token {
	t.Helper()
	b, err := fx.store.Get(scope, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := ParseToken(b)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// checkNoSecrets fails when a token of the fixture is in s.
func checkNoSecrets(t *testing.T, what, s string) {
	t.Helper()
	for _, v := range []string{testAccess, testRefresh, "NEWACCESS", "NEWREFRESH"} {
		if strings.Contains(s, v) {
			t.Errorf("%s shows a token: %q", what, s)
		}
	}
}

func TestRefresherFresh(t *testing.T) {
	fx := newRefreshFixture(t, 10*time.Minute)
	ch, stop := fx.bus.Subscribe(events.Filter{Types: []string{events.TypeOAuthRefresh}})
	defer stop()

	// The token does not expire within the margin: no upstream call.
	tok, err := fx.ref.Fresh(context.Background(), secrets.ScopeGlobal, "anthropic", 5*time.Minute)
	if err != nil || tok.AccessToken != testAccess {
		t.Fatalf("Fresh of a token that does not expire: %v, %v", tok, err)
	}
	if n := fx.srv.calls.Load(); n != 0 {
		t.Fatalf("upstream calls for a fresh token: %d", n)
	}

	// It expires within a larger margin: one refresh.
	tok, err = fx.ref.Fresh(context.Background(), secrets.ScopeGlobal, "anthropic", 15*time.Minute)
	if err != nil {
		t.Fatalf("Fresh: %v", err)
	}
	if !strings.HasPrefix(tok.AccessToken, "sk-ant-oat01-NEWACCESS0001") || !strings.HasPrefix(tok.RefreshToken, "sk-ant-ort01-NEWREFRESH0001") {
		t.Fatalf("Fresh did not return the new tokens: %v", tok)
	}
	if want := fx.clock.Now().Add(time.Hour); !tok.ExpiresAt.Equal(want) {
		t.Errorf("ExpiresAt = %v, want %v", tok.ExpiresAt, want)
	}
	if !tok.RefreshedAt.Equal(fx.clock.Now()) || tok.NeedsLogin || tok.Account.Email != "dev@example.com" || tok.Origin != OriginHost {
		t.Errorf("Fresh lost fields of the record: %+v", tok.LogValue())
	}
	if got := fx.stored(t, secrets.ScopeGlobal); got.AccessToken != tok.AccessToken || got.RefreshToken != tok.RefreshToken {
		t.Errorf("the store does not have the new record")
	}
	if fx.srv.seen[0] != testRefresh {
		t.Errorf("the refresh request did not send the stored refresh token")
	}

	select {
	case e := <-ch:
		d, ok := e.Data.(events.OAuthRefresh)
		if !ok || !d.OK || d.Scope != secrets.ScopeGlobal || d.Service != "anthropic" || e.Sandbox != "" || d.Error != "" {
			t.Errorf("refresh event: %+v %+v", e, e.Data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no oauth.refresh event")
	}
	checkNoSecrets(t, "the log", fx.logs.String())
}

// TestRefresherRequest checks the refresh request: the encoding, the client
// ID, the refresh token and the scopes of the provider.
func TestRefresherRequest(t *testing.T) {
	var got TokenRequest
	var ct string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ct = r.Header.Get("Content-Type")
		got, _ = ParseTokenRequest(ct, body)
		_, _ = io.WriteString(w, `{"access_token":"sk-ant-oat01-NEWACCESSXXXXXXXXXXXX","expires_in":60}`)
	}))
	defer srv.Close()
	p, _ := LookupProvider(ProviderAnthropic)
	p.TokenURLs = []string{srv.URL + "/v1/oauth/token"}
	store := secrets.NewMemory()
	tok := sampleToken()
	tok.ExpiresAt = time.Now().Add(-time.Minute)
	b, _ := tok.Encode()
	_ = store.Set("my-sandbox", "anthropic", b)
	r, err := NewRefresher(RefresherOptions{Store: store, Providers: ProviderList{p}})
	if err != nil {
		t.Fatal(err)
	}
	n, err := r.Fresh(context.Background(), "my-sandbox", "anthropic", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if ct != ContentTypeJSON || got.GrantType != GrantRefreshToken || got.RefreshToken != testRefresh ||
		got.ClientID != tok.ClientID || got.Scope != "user:inference user:profile" {
		t.Errorf("refresh request: content type %q, %v, scope %q", ct, got, got.Scope)
	}
	// A refresh answer with no refresh token keeps the old one.
	if n.RefreshToken != testRefresh {
		t.Errorf("the record lost its refresh token")
	}
	if b, _ := store.Get(secrets.ScopeGlobal, "anthropic"); b != nil {
		t.Errorf("the refresh wrote to the global scope")
	}
}

// TestRefresherConcurrent: 100 callers at the same time make one upstream
// call, and all get the new record.
func TestRefresherConcurrent(t *testing.T) {
	fx := newRefreshFixture(t, 30*time.Second)
	fx.srv.block = make(chan struct{})
	unblock := sync.OnceFunc(func() { close(fx.srv.block) })
	defer unblock() // so that the server can close when the test fails
	const n = 100
	var wg sync.WaitGroup
	toks := make([]Token, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			toks[i], errs[i] = fx.ref.Fresh(context.Background(), secrets.ScopeGlobal, "anthropic", time.Minute)
		}()
	}
	<-fx.srv.started
	waittest.Blocked(t, n, "oauth.wait")
	unblock()
	wg.Wait()
	if c := fx.srv.calls.Load(); c != 1 {
		t.Fatalf("upstream calls: %d, want 1", c)
	}
	for i := range n {
		if errs[i] != nil || !strings.HasPrefix(toks[i].AccessToken, "sk-ant-oat01-NEWACCESS0001") {
			t.Fatalf("caller %d: %v, %v", i, toks[i], errs[i])
		}
	}
}

// TestRefresherRotation: each refresh sends the refresh token of the last
// one, and the store keeps the rotated token.
func TestRefresherRotation(t *testing.T) {
	fx := newRefreshFixture(t, 30*time.Second)
	fx.srv.expiresIn = 30 // shorter than the margin, so each call refreshes
	ctx := context.Background()
	t1, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// Within the interval: no upstream call, the stored record comes back.
	t2, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute)
	if err != nil || t2.AccessToken != t1.AccessToken || fx.srv.calls.Load() != 1 {
		t.Fatalf("Fresh within the interval: %v, %v, %d calls", t2, err, fx.srv.calls.Load())
	}
	fx.clock.Add(RefreshInterval + time.Second)
	t3, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if fx.srv.calls.Load() != 2 {
		t.Fatalf("upstream calls: %d, want 2", fx.srv.calls.Load())
	}
	if fx.srv.seen[1] != t1.RefreshToken || t3.RefreshToken == t1.RefreshToken {
		t.Errorf("the second refresh did not send the rotated refresh token")
	}
	if got := fx.stored(t, secrets.ScopeGlobal); got.RefreshToken != t3.RefreshToken {
		t.Errorf("the store does not keep the last rotated refresh token")
	}
}

// TestRefresherFailureWaits: after a failed refresh, the next upstream call
// waits for the interval, and the callers get the old record.
func TestRefresherFailureWaits(t *testing.T) {
	fx := newRefreshFixture(t, 30*time.Second)
	fx.srv.status, fx.srv.body = http.StatusServiceUnavailable, "down "+testRefresh
	ctx := context.Background()
	tok, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute)
	if err == nil || tok.AccessToken != testAccess {
		t.Fatalf("Fresh with a failing provider: %v, %v", tok, err)
	}
	checkNoSecrets(t, "the error", err.Error())
	tok, err2 := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute)
	if err2 == nil || err2.Error() != err.Error() || tok.AccessToken != testAccess || fx.srv.calls.Load() != 1 {
		t.Fatalf("Fresh within the interval after a failure: %v, %v, %d calls", tok, err2, fx.srv.calls.Load())
	}
	fx.srv.mu.Lock()
	fx.srv.status = 0
	fx.srv.mu.Unlock()
	fx.clock.Add(RefreshInterval)
	tok, err = fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute)
	if err != nil || fx.srv.calls.Load() != 2 || tok.AccessToken == testAccess {
		t.Fatalf("Fresh after the interval: %v, %v, %d calls", tok, err, fx.srv.calls.Load())
	}
}

// TestRefresherInvalidGrant: a refused refresh token marks the record and
// sends an alert. No upstream call follows until a new login.
func TestRefresherInvalidGrant(t *testing.T) {
	fx := newRefreshFixture(t, 30*time.Second)
	fx.srv.valid = "sk-ant-ort01-SOMETHINGELSE"
	alerts, stop := fx.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert, events.TypeOAuthRefresh}})
	defer stop()
	ctx := context.Background()
	tok, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute)
	if !errors.Is(err, ErrNeedsLogin) || !errors.Is(err, ErrProviderRefused) || !tok.NeedsLogin {
		t.Fatalf("Fresh with a refused refresh token: %v, %v", tok, err)
	}
	checkNoSecrets(t, "the error", err.Error())
	if !fx.stored(t, secrets.ScopeGlobal).NeedsLogin {
		t.Error("the stored record has no NeedsLogin")
	}
	var sawAlert, sawRefresh bool
	for !sawAlert || !sawRefresh {
		select {
		case e := <-alerts:
			b, _ := json.Marshal(e)
			checkNoSecrets(t, "the event", string(b))
			switch d := e.Data.(type) {
			case events.Alert:
				sawAlert = true
				if d.Kind != events.AlertOAuthNeedsLogin || d.Details["service"] != "anthropic" ||
					!strings.Contains(d.Message, "sandpit secret login anthropic") || strings.Contains(d.Message, "--sandbox") {
					t.Errorf("alert: %+v", d)
				}
			case events.OAuthRefresh:
				sawRefresh = true
				if d.OK || !strings.Contains(d.Error, "invalid_grant") {
					t.Errorf("refresh event: %+v", d)
				}
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("events: alert %v, refresh %v", sawAlert, sawRefresh)
		}
	}

	// Later calls make no upstream call, also after the interval.
	fx.clock.Add(time.Hour)
	if _, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("Fresh of a record that needs a login: %v", err)
	}
	if fx.srv.calls.Load() != 1 {
		t.Errorf("upstream calls: %d, want 1", fx.srv.calls.Load())
	}

	// A new login replaces the record and can refresh at once.
	n := sampleToken()
	n.RefreshToken = fx.srv.valid
	n.ExpiresAt = fx.clock.Now().Add(10 * time.Second)
	if err := fx.ref.Save(secrets.ScopeGlobal, "anthropic", n); err != nil {
		t.Fatal(err)
	}
	if tok, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute); err != nil || tok.NeedsLogin {
		t.Errorf("Fresh after a new login: %v, %v", tok, err)
	}
	checkNoSecrets(t, "the log", fx.logs.String())
}

// TestRefresherSandboxAlert: the alert of a sandbox scope names the sandbox.
func TestRefresherSandboxAlert(t *testing.T) {
	fx := newRefreshFixture(t, time.Hour)
	tok := sampleToken()
	tok.ExpiresAt = fx.clock.Now()
	if err := fx.ref.Save("dev-box", "anthropic", tok); err != nil {
		t.Fatal(err)
	}
	fx.srv.valid = "other"
	ch, stop := fx.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}, Sandbox: "dev-box"})
	defer stop()
	if _, err := fx.ref.Fresh(context.Background(), "dev-box", "anthropic", time.Minute); !errors.Is(err, ErrNeedsLogin) {
		t.Fatalf("Fresh: %v", err)
	}
	select {
	case e := <-ch:
		if d := e.Data.(events.Alert); !strings.Contains(d.Message, "--sandbox dev-box") || d.Details["scope"] != "dev-box" {
			t.Errorf("alert: %+v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no alert for the sandbox")
	}
	if fx.stored(t, secrets.ScopeGlobal).NeedsLogin {
		t.Error("the global record got NeedsLogin")
	}
}

// TestRefresherCompareAndSet: a login that writes the record while a
// refresh runs stays in the store.
func TestRefresherCompareAndSet(t *testing.T) {
	fx := newRefreshFixture(t, 30*time.Second)
	fx.srv.block = make(chan struct{})
	done := make(chan Token)
	go func() {
		tok, _ := fx.ref.Fresh(context.Background(), secrets.ScopeGlobal, "anthropic", time.Minute)
		done <- tok
	}()
	<-fx.srv.started
	login := sampleToken()
	login.AccessToken = "sk-ant-oat01-LOGINACCESSXXXXXXXXXXXX"
	login.RefreshToken = "sk-ant-ort01-LOGINREFRESHXXXXXXXXXXX"
	login.ExpiresAt = fx.clock.Now().Add(8 * time.Hour)
	if err := fx.ref.Save(secrets.ScopeGlobal, "anthropic", login); err != nil {
		t.Fatal(err)
	}
	close(fx.srv.block)
	tok := <-done
	if tok.AccessToken != login.AccessToken {
		t.Errorf("Fresh returned the refreshed record, not the newer login")
	}
	if got := fx.stored(t, secrets.ScopeGlobal); got.AccessToken != login.AccessToken || got.RefreshToken != login.RefreshToken {
		t.Errorf("the refresh wrote over the newer login")
	}
}

// TestRefresherStaleToken: a caller that read the record before a refresh
// ended does not send the rotated refresh token again.
func TestRefresherStaleToken(t *testing.T) {
	fx := newRefreshFixture(t, 30*time.Second)
	ctx := context.Background()
	if _, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute); err != nil {
		t.Fatal(err)
	}
	// The interval ends, but the record is fresh now: the run reads it
	// again and makes no call.
	fx.clock.Add(time.Minute)
	old := sampleToken()
	old.ExpiresAt = fx.clock.Now()
	rs := fx.ref.record(secrets.ScopeGlobal, "anthropic")
	c := &refreshCall{done: make(chan struct{})}
	fx.ref.run(secrets.ScopeGlobal, "anthropic", time.Minute, rs, c, old)
	if c.err != nil || c.tok.RefreshToken == testRefresh || fx.srv.calls.Load() != 1 {
		t.Errorf("run with a stale record: %v, %v, %d calls", c.tok, c.err, fx.srv.calls.Load())
	}
}

// TestRefresherCallerContext: a caller whose context ends gets the old
// record at once, and the refresh still ends and saves the new record.
func TestRefresherCallerContext(t *testing.T) {
	fx := newRefreshFixture(t, 30*time.Second)
	fx.srv.block = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error)
	go func() {
		_, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "anthropic", time.Minute)
		res <- err
	}()
	<-fx.srv.started
	cancel()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("Fresh with a cancelled context: %v", err)
	}
	close(fx.srv.block)
	deadline := time.Now().Add(5 * time.Second)
	for fx.stored(t, secrets.ScopeGlobal).AccessToken == testAccess {
		if time.Now().After(deadline) {
			t.Fatal("the refresh did not save the new record")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRefresherErrors(t *testing.T) {
	fx := newRefreshFixture(t, 0)
	ctx := context.Background()
	store := fx.store

	if _, err := fx.ref.Fresh(ctx, "my-sandbox", "anthropic", time.Minute); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("missing record: %v", err)
	}
	_ = store.Set(secrets.ScopeGlobal, "openai", []byte("sk-proj-APIKEY"))
	if _, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "openai", time.Minute); !errors.Is(err, ErrNotOAuth) {
		t.Errorf("API key: %v", err)
	}
	for _, scope := range []string{secrets.ScopeSystem, "", "../x"} {
		if _, err := fx.ref.Fresh(ctx, scope, "anthropic", time.Minute); err == nil {
			t.Errorf("scope %q: no error", scope)
		}
		if err := fx.ref.Save(scope, "anthropic", sampleToken()); err == nil {
			t.Errorf("Save in scope %q: no error", scope)
		}
	}
	// A record of another provider than the provider of the service.
	other := sampleToken()
	other.ExpiresAt = fx.clock.Now()
	_ = fx.ref.Save(secrets.ScopeGlobal, "openai", other)
	if _, err := fx.ref.Fresh(ctx, secrets.ScopeGlobal, "openai", time.Minute); !errors.Is(err, errRefreshProvider) {
		t.Errorf("record of another provider: %v", err)
	}
	// No refresh token.
	noRT := sampleToken()
	noRT.RefreshToken = ""
	noRT.ExpiresAt = fx.clock.Now()
	_ = fx.ref.Save("box", "anthropic", noRT)
	if tok, err := fx.ref.Fresh(ctx, "box", "anthropic", time.Minute); !errors.Is(err, ErrNoRefreshToken) || tok.AccessToken != testAccess {
		t.Errorf("no refresh token: %v, %v", tok, err)
	}
	if fx.srv.calls.Load() != 0 {
		t.Errorf("upstream calls: %d", fx.srv.calls.Load())
	}
	if _, err := NewRefresher(RefresherOptions{}); err == nil {
		t.Error("NewRefresher with no store: no error")
	}
	bad := fx.srv.provider()
	bad.TokenURLs = []string{"http://example.com/token"}
	if _, err := NewRefresher(RefresherOptions{Store: store, Providers: ProviderList{bad}}); err == nil {
		t.Error("NewRefresher with a bad provider: no error")
	}
}

// TestRefresherBadAnswers: answers that the Refresher must refuse. The
// record stays as it was, and no error shows a token.
func TestRefresherBadAnswers(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"too large", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"access_token":"` + strings.Repeat("a", MaxTokenResponse) + `"}`))
		}, "too large"},
		{"not JSON", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "<html>"+testRefresh+"</html>")
		}, "not valid"},
		{"no access token", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"token_type":"Bearer"}`)
		}, "access token"},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.com/?"+testRefresh, http.StatusTemporaryRedirect)
		}, "HTTP status 307"},
		{"error with 200", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"error":"server_error","error_description":"`+testRefresh+`"}`)
		}, "server_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			p, _ := LookupProvider(ProviderAnthropic)
			p.TokenURLs = []string{srv.URL}
			store := secrets.NewMemory()
			tok := sampleToken()
			tok.ExpiresAt = time.Now()
			b, _ := tok.Encode()
			_ = store.Set(secrets.ScopeGlobal, "anthropic", b)
			r, err := NewRefresher(RefresherOptions{Store: store, Providers: ProviderList{p}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Fresh(context.Background(), secrets.ScopeGlobal, "anthropic", time.Minute)
			if err == nil || !strings.Contains(err.Error(), tc.want) || got.AccessToken != testAccess {
				t.Fatalf("Fresh: %v, %v; want an error with %q", got, err, tc.want)
			}
			checkNoSecrets(t, "the error", err.Error())
			if b2, _ := store.Get(secrets.ScopeGlobal, "anthropic"); !bytes.Equal(b, b2) {
				t.Error("the record changed")
			}
		})
	}
}
