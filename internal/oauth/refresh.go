package oauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Limits of a refresh on the host.
const (
	// RefreshInterval is the shortest time between two upstream refreshes
	// of one record. A refresh that fails is also an attempt.
	RefreshInterval = 30 * time.Second
	// RefreshTimeout is the longest time of one upstream refresh.
	RefreshTimeout = 30 * time.Second
)

// The errors of a Refresher. Each one has a fixed text, so that an error
// never quotes a token.
var (
	// ErrNotOAuth tells that the secret is not an OAuth record (for
	// example an API key).
	ErrNotOAuth = errors.New("the secret is not an OAuth record")
	// ErrNeedsLogin tells that the provider refused the refresh token
	// (invalid_grant), so the user must log in again.
	ErrNeedsLogin = errors.New("the OAuth login has expired: log in again")
	// ErrNoRefreshToken tells that the access token expires and the record
	// has no refresh token to get a new one.
	ErrNoRefreshToken = errors.New("the OAuth record has no refresh token")
	// errRefreshScope is returned for a scope that cannot keep an OAuth
	// record.
	errRefreshScope = errors.New("invalid secret scope or service name for an OAuth record")
	// errRefreshProvider is returned for a record of a provider that the
	// daemon does not know, or of a provider of another service.
	errRefreshProvider = errors.New("the OAuth record names a provider that does not belong to the service")
	// errRefreshAnswer is returned for an answer that has no valid token.
	errRefreshAnswer = errors.New("the token response of the OAuth provider is not valid")
)

// RefresherOptions configure NewRefresher.
type RefresherOptions struct {
	// Store keeps the OAuth records. It is required.
	Store secrets.Store
	// Providers are the OAuth providers. Nil means the built-in providers.
	// Tests give providers with the URLs of fake servers.
	Providers ProviderList
	// HTTPClient sends the refresh requests. Nil means a client with the
	// default transport. The daemon gives a client that uses its upstream
	// proxy and CA settings, as the gateway does. The Refresher never
	// follows a redirect of the token endpoint.
	HTTPClient *http.Client
	// Bus gets an oauth.refresh event for each upstream refresh, and an
	// alert of kind oauth-needs-login when the provider refuses the
	// refresh token. Nil means no events.
	Bus *events.Bus
	// Logger gets a line for each upstream refresh. Nil means no log.
	Logger *slog.Logger
	// Interval is the shortest time between two upstream refreshes of
	// one record. Zero means RefreshInterval.
	Interval time.Duration
	// Timeout is the longest time of one upstream refresh. Zero means
	// RefreshTimeout.
	Timeout time.Duration
	// Now gives the time, for tests. Nil means time.Now.
	Now func() time.Time
}

// Refresher refreshes the OAuth records of the secret store on the host.
// The guest never sends a refresh token upstream: the gateway calls Fresh,
// and the guest gets only new placeholders.
//
// For each record (secret scope and service), at most one upstream refresh
// runs at a time, and at most one starts in each Interval. Callers that
// come while a refresh runs wait for its result. The refresh runs with its
// own deadline (Timeout), not with the context of a caller: when the
// provider rotates the refresh token, a stopped refresh would lose the new
// one, and the user would have to log in again.
//
// Before it writes the new record, the Refresher reads the record again,
// and it writes only when the record still has the refresh token that it
// sent (compare and set). So a new login that comes while a refresh runs
// always stays. A login on the host should write its record with Save,
// which takes the same lock.
//
// A Refresher is safe for use by more than one goroutine.
type Refresher struct {
	store     secrets.Store
	providers ProviderList
	client    *http.Client
	bus       *events.Bus
	log       *slog.Logger
	interval  time.Duration
	timeout   time.Duration
	now       func() time.Time

	mu      sync.Mutex
	records map[recordKey]*recordState
}

// recordKey names one OAuth record.
type recordKey struct{ scope, service string }

// recordState is what the Refresher knows about one record.
type recordState struct {
	// write is held to read, compare and write the stored record.
	write sync.Mutex

	// The fields below are guarded by Refresher.mu.

	// call is the refresh that runs, or nil.
	call *refreshCall
	// last is the start time of the last upstream refresh, and lastErr is
	// its error.
	last    time.Time
	lastErr error
}

// refreshCall is one upstream refresh. done is closed when tok and err are
// set.
type refreshCall struct {
	done chan struct{}
	tok  Token
	err  error
}

// NewRefresher returns a Refresher. It checks the providers.
func NewRefresher(o RefresherOptions) (*Refresher, error) {
	if o.Store == nil {
		return nil, errors.New("oauth: a Refresher needs a secret store")
	}
	providers := o.Providers
	if providers == nil {
		providers = Providers()
	}
	if err := providers.Validate(); err != nil {
		return nil, err
	}
	r := &Refresher{
		store:     o.Store,
		providers: providers,
		bus:       o.Bus,
		log:       o.Logger,
		interval:  o.Interval,
		timeout:   o.Timeout,
		now:       o.Now,
		records:   make(map[recordKey]*recordState),
	}
	if r.interval <= 0 {
		r.interval = RefreshInterval
	}
	if r.timeout <= 0 {
		r.timeout = RefreshTimeout
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	// A copy of the client, so that the redirect rule does not change the
	// client of the caller.
	c := &http.Client{Transport: http.DefaultTransport}
	if o.HTTPClient != nil {
		cp := *o.HTTPClient
		c = &cp
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	r.client = c
	return r, nil
}

// validRecordScope tells if scope can keep an OAuth record: the global
// scope or the scope of a sandbox, never the system scope.
func validRecordScope(scope string) bool {
	return secrets.ValidName(scope) && scope != secrets.ScopeSystem
}

// Load reads the OAuth record of the secret scope and the service. A
// missing secret gives an error that wraps secrets.ErrNotFound. A secret
// that is not an OAuth record gives ErrNotOAuth.
func (r *Refresher) Load(scope, service string) (Token, error) {
	if !validRecordScope(scope) || !secrets.ValidName(service) {
		return Token{}, errRefreshScope
	}
	v, err := r.store.Get(scope, service)
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			return Token{}, err
		}
		return Token{}, fmt.Errorf("read the OAuth record of service %s: %w", service, err)
	}
	if !IsToken(v) {
		return Token{}, ErrNotOAuth
	}
	return ParseToken(v)
}

// Save writes the OAuth record of the secret scope and the service. It
// takes the lock of the record, so that a refresh that runs at the same
// time does not write over it. It also lets the next Fresh refresh at
// once, with no wait for Interval.
func (r *Refresher) Save(scope, service string, t Token) error {
	if !validRecordScope(scope) || !secrets.ValidName(service) {
		return errRefreshScope
	}
	b, err := t.Encode()
	if err != nil {
		return err
	}
	rs := r.record(scope, service)
	rs.write.Lock()
	defer rs.write.Unlock()
	if err := r.store.Set(scope, service, b); err != nil {
		return fmt.Errorf("write the OAuth record of service %s: %w", service, err)
	}
	r.mu.Lock()
	rs.last, rs.lastErr = time.Time{}, nil
	r.mu.Unlock()
	return nil
}

// record returns the state of a record, and makes it when it is new.
func (r *Refresher) record(scope, service string) *recordState {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := recordKey{scope, service}
	rs := r.records[k]
	if rs == nil {
		rs = &recordState{}
		r.records[k] = rs
	}
	return rs
}

// Fresh returns the OAuth record of the secret scope and the service. When
// the access token expires within margin, Fresh first refreshes the record
// with the provider and saves the new record in the secret store.
//
//   - A record that does not expire within margin comes back with no
//     upstream call.
//   - When a refresh of the record runs, Fresh waits for its result, or
//     until ctx ends.
//   - When the last refresh of the record started less than Interval ago,
//     Fresh makes no upstream call. It returns the stored record and the
//     error of that refresh.
//   - When the provider refuses the refresh token (invalid_grant), the
//     record gets NeedsLogin, an alert tells the user to log in again, and
//     the error is ErrNeedsLogin. A record with NeedsLogin is not
//     refreshed again until a new login replaces it.
//
// On an error, Fresh still returns the newest record that it read, when it
// has one, so that a caller can go on with the old access token. The text
// of an error never contains a token.
func (r *Refresher) Fresh(ctx context.Context, scope, service string, margin time.Duration) (Token, error) {
	t, err := r.Load(scope, service)
	if err != nil {
		return Token{}, err
	}
	if !t.ExpiresWithin(r.now(), margin) {
		return t, nil
	}
	switch {
	case t.NeedsLogin:
		return t, ErrNeedsLogin
	case t.RefreshToken == "":
		return t, ErrNoRefreshToken
	}

	rs := r.record(scope, service)
	r.mu.Lock()
	if c := rs.call; c != nil {
		r.mu.Unlock()
		return wait(ctx, c, t)
	}
	if now := r.now(); !rs.last.IsZero() && now.Sub(rs.last) < r.interval {
		lastErr := rs.lastErr
		r.mu.Unlock()
		// A refresh ended a moment ago, so the stored record can be new.
		n, err := r.Load(scope, service)
		if err != nil {
			return t, err
		}
		if !n.ExpiresWithin(r.now(), margin) {
			return n, nil
		}
		return n, lastErr
	}
	c := &refreshCall{done: make(chan struct{})}
	rs.call = c
	rs.last = r.now()
	r.mu.Unlock()

	go r.run(scope, service, margin, rs, c, t)
	return wait(ctx, c, t)
}

// wait waits for the result of c, or until ctx ends. old is the record
// that the caller read before.
func wait(ctx context.Context, c *refreshCall, old Token) (Token, error) {
	select {
	case <-c.done:
		if c.tok.AccessToken == "" {
			return old, c.err
		}
		return c.tok, c.err
	case <-ctx.Done():
		return old, ctx.Err()
	}
}

// run does one upstream refresh and gives its result to the waiters. It
// reads the record again first: when another refresh or a login wrote a
// record that does not expire within margin, or that has another refresh
// token, run uses that record and makes no upstream call. So the Refresher
// never sends a refresh token that the provider already rotated, which a
// provider can take as a stolen token.
func (r *Refresher) run(scope, service string, margin time.Duration, rs *recordState, c *refreshCall, old Token) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	var tok Token
	var err error
	cur, lerr := r.Load(scope, service)
	switch {
	case lerr != nil:
		tok, err = old, lerr
	case cur.RefreshToken != old.RefreshToken || !cur.ExpiresWithin(r.now(), margin):
		tok = cur
	case cur.NeedsLogin:
		tok, err = cur, ErrNeedsLogin
	default:
		tok, err = r.refresh(ctx, scope, service, rs, cur)
	}
	r.mu.Lock()
	rs.call = nil
	rs.lastErr = err
	r.mu.Unlock()
	c.tok, c.err = tok, err
	close(c.done)
}

// refresh sends the refresh request for old, and saves the new record with
// a compare and set on the refresh token. It returns the record that is
// now in the store, or old when it has no newer one.
func (r *Refresher) refresh(ctx context.Context, scope, service string, rs *recordState, old Token) (Token, error) {
	p, ok := r.providers.Lookup(old.Provider)
	if !ok || p.Service != service {
		r.publish(scope, service, errRefreshProvider)
		return old, errRefreshProvider
	}
	resp, err := r.send(ctx, p, old)
	if err != nil {
		if resp.Error == "invalid_grant" {
			return r.needsLogin(scope, service, rs, old, err)
		}
		r.publish(scope, service, err)
		return old, err
	}
	n, err := old.Refreshed(resp, r.now())
	if err != nil {
		if !errors.Is(err, ErrProviderRefused) {
			err = fmt.Errorf("%w: %w", errRefreshAnswer, err)
		}
		r.publish(scope, service, err)
		return old, err
	}
	b, err := n.Encode()
	if err != nil {
		err = fmt.Errorf("%w: %w", errRefreshAnswer, err)
		r.publish(scope, service, err)
		return old, err
	}

	rs.write.Lock()
	defer rs.write.Unlock()
	cur, err := r.Load(scope, service)
	if err != nil {
		// The record went away, for example with "sandpit secret rm".
		// Do not write it again.
		err = fmt.Errorf("read the OAuth record again before the write: %w", err)
		r.publish(scope, service, err)
		return old, err
	}
	if cur.RefreshToken != old.RefreshToken {
		// A new login or another refresh wrote the record in between.
		// It wins.
		r.log.Info("oauth: the record changed while the refresh ran; kept the newer record",
			"scope", scope, "service", service)
		return cur, nil
	}
	if err := r.store.Set(scope, service, b); err != nil {
		err = fmt.Errorf("write the OAuth record of service %s: %w", service, err)
		r.publish(scope, service, err)
		return old, err
	}
	r.log.Info("oauth: refreshed the token on the host", "scope", scope, "service", service,
		"provider", p.Name, "expires_at", n.ExpiresAt)
	r.publish(scope, service, nil)
	return n, nil
}

// send posts the refresh request for t to the first token URL of p, and
// reads the answer. An error answer of the provider gives the parsed
// answer and an error that wraps ErrProviderRefused.
func (r *Refresher) send(ctx context.Context, p Provider, t Token) (TokenResponse, error) {
	ct, body, err := p.RefreshRequest(t).Encode()
	if err != nil {
		return TokenResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURLs[0], bytes.NewReader(body))
	if err != nil {
		return TokenResponse{}, errors.New("the token URL of the OAuth provider is not valid")
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Accept", ContentTypeJSON)
	res, err := r.client.Do(req)
	if err != nil {
		// The text of a net/http error has the method and the URL, which
		// has no query, and no body.
		return TokenResponse{}, fmt.Errorf("send the refresh request to the OAuth provider: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, MaxTokenResponse+1))
	if err != nil {
		return TokenResponse{}, fmt.Errorf("read the answer of the OAuth provider: %w", err)
	}
	if len(b) > MaxTokenResponse {
		return TokenResponse{}, ErrTooLarge
	}
	tr, perr := ParseTokenResponse(b)
	if perr == nil && tr.IsError() {
		return tr, providerError(tr)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return TokenResponse{}, fmt.Errorf("the OAuth provider answered the refresh with HTTP status %d", res.StatusCode)
	}
	if perr != nil {
		return TokenResponse{}, fmt.Errorf("%w: %w", errRefreshAnswer, perr)
	}
	return tr, nil
}

// needsLogin marks the record with NeedsLogin after the provider refused
// its refresh token, when the record still has that refresh token, and
// tells the user to log in again.
func (r *Refresher) needsLogin(scope, service string, rs *recordState, old Token, cause error) (Token, error) {
	err := fmt.Errorf("%w (%w)", ErrNeedsLogin, cause)
	rs.write.Lock()
	cur, lerr := r.Load(scope, service)
	if lerr == nil && cur.RefreshToken == old.RefreshToken && !cur.NeedsLogin {
		cur.NeedsLogin = true
		if b, eerr := cur.Encode(); eerr == nil {
			if serr := r.store.Set(scope, service, b); serr != nil {
				r.log.Warn("oauth: cannot mark the record for a new login", "scope", scope,
					"service", service, "error", serr)
			}
		}
	}
	rs.write.Unlock()
	switch {
	case lerr != nil:
		// The record went away, for example with "sandpit secret rm", so
		// there is no login to repair.
		r.publish(scope, service, err)
		return old, err
	case cur.RefreshToken != old.RefreshToken:
		// A new login came while the refresh ran. It has another refresh
		// token, so it still works.
		return cur, nil
	}
	r.log.Warn("oauth: the provider refused the refresh token; the user must log in again",
		"scope", scope, "service", service)
	r.publish(scope, service, err)
	if r.bus != nil {
		cmd := "sandpit secret login " + service
		sandbox := ""
		if scope != secrets.ScopeGlobal {
			cmd += " --sandbox " + scope
			sandbox = scope
		}
		r.bus.Alert(sandbox, events.Alert{
			Kind: events.AlertOAuthNeedsLogin,
			Message: fmt.Sprintf("The OAuth login of service %s (scope %s) has expired, and Sandpit cannot refresh it. Log in again with: %s",
				service, scope, cmd),
			Details: map[string]string{"scope": scope, "service": service, "provider": old.Provider},
		})
	}
	return cur, err
}

// publish sends the oauth.refresh event of one upstream refresh. err is nil
// for a refresh that worked.
func (r *Refresher) publish(scope, service string, err error) {
	if err != nil {
		r.log.Warn("oauth: token refresh failed", "scope", scope, "service", service, "error", err)
	}
	if r.bus == nil {
		return
	}
	data := events.OAuthRefresh{Scope: scope, Service: service, OK: err == nil}
	if err != nil {
		data.Error = cleanText(err.Error(), 512)
	}
	sandbox := ""
	if scope != secrets.ScopeGlobal {
		sandbox = scope
	}
	r.bus.Publish(events.Event{Type: events.TypeOAuthRefresh, Sandbox: sandbox, Data: data})
}
