package mcpserve

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file selects the API token of the server: a token that the user
// gives, or a temporary token that the server makes and revokes. It also
// has the bearer token of the HTTP transport.
//
// A token that the user gives is used as it is: the server never makes a
// token with it, because only the admin scope can make a token. The
// server reads the scope of the token from the daemon (SystemInfo.client).
//
// With no token, the client has the admin scope on the local socket. The
// server then makes an ephemeral token with the run scope (the read scope
// for a read-only server). The daemon keeps an ephemeral token in memory
// only, so it stops when the daemon stops. The token expires after 24
// hours. The server makes a new token after 12 hours, so that a server
// that runs for days keeps working. When the daemon refuses the token, for
// example after a restart of the daemon or after a sleep of the computer
// that is longer than the lifetime, the server makes a new token at once
// (at most one time in 30 seconds) and sends the request again. Close
// revokes the tokens of the server.

// Limits of the tokens.
const (
	// ephemeralLifetime is the time until an ephemeral token expires.
	ephemeralLifetime = 24 * time.Hour
	// maxTokenFile is the largest token file that ReadTokenFile reads.
	maxTokenFile = 4 << 10
	// maxTokenValue is the longest token that ReadTokenFile accepts.
	maxTokenValue = 1024
	// tokenNamePrefix starts the name of each ephemeral token.
	tokenNamePrefix = "mcp-serve-"
	// tokenDescription is the description of each ephemeral token.
	tokenDescription = "Temporary token of sandpit mcp serve"
	// renewTimeout limits one renewal of the ephemeral token.
	renewTimeout = 30 * time.Second
	// minRefusedRenewal is the shortest time between two renewals after
	// the daemon refused the token.
	minRefusedRenewal = 30 * time.Second
)

// AccessOptions select the API token of a server. See Acquire.
type AccessOptions struct {
	// ReadOnly gives the server the read scope, also when the token has
	// a higher scope. An ephemeral token then has the read scope.
	ReadOnly bool
	// Roots are the host folders of an ephemeral token with the run
	// scope: the token can use only these folders as a workspace or a
	// mount. Each root must be an absolute path. With no roots, the token
	// can make only sandboxes with no workspace. A token that the user
	// gives keeps its own roots.
	Roots []string
	// ClientOptions are more options of the client of an ephemeral token,
	// for example client.WithUserAgent. Do not give WithToken or
	// WithHTTPClient.
	ClientOptions []client.Option
	// Logger gets the warnings of the token renewal. Nil discards them.
	// The log never has a token value.
	Logger *slog.Logger

	// lifetime is the time until an ephemeral token expires. Zero is
	// ephemeralLifetime. Tests make it shorter.
	lifetime time.Duration
}

// Access is the access of a server to the daemon: a client and the scope
// of its token. Make it with Acquire, give Client and Scope to Options,
// and call Close at the end.
type Access struct {
	// Client is the client for Options.Client.
	Client *client.Client
	// Scope is the scope for Options.Scope: the scope of the token, or
	// read for a read-only server.
	Scope string
	// TokenID and TokenName identify the token: the first token for an
	// ephemeral token. They are empty when the client has no token.
	TokenID   string
	TokenName string
	// Ephemeral is true when Acquire made the token. Close revokes it.
	Ephemeral bool

	admin    *client.Client
	bearer   *bearerTransport
	log      *slog.Logger
	create   api.TokenCreate
	lifetime time.Duration

	mu     sync.Mutex
	closed bool
	issued []string // IDs of the ephemeral tokens, oldest first

	// renewMu lets only one renewal run at a time. lastRefused is the
	// time of the last renewal after the daemon refused the token.
	renewMu     sync.Mutex
	lastRefused time.Time

	// stopCtx ends when Close starts: the renewals stop. stopped closes
	// when renewLoop returns.
	stopCtx    context.Context
	stopCancel context.CancelFunc
	stopped    chan struct{}
	once       sync.Once
}

// Acquire selects the token of a server for the client c.
//
// When c has a token (client.WithToken, SANDPIT_TOKEN or a saved host),
// Acquire uses c and the token as they are, with the scope of the token.
// It makes no token. When c has no token and has the admin scope (the
// local socket), Acquire makes an ephemeral token with the run scope (read
// with ReadOnly) and the roots of opts, and a new client that uses it.
// The errors never have a token value.
func Acquire(ctx context.Context, c *client.Client, opts AccessOptions) (*Access, error) {
	if c == nil {
		return nil, errors.New("mcpserve: the client is missing")
	}
	info, err := c.SystemInfo(ctx)
	if err != nil {
		return nil, err
	}
	ca := info.Client
	if ca == nil {
		return nil, errors.New("mcpserve: the daemon does not tell the scope of this client: update the daemon")
	}
	scope := string(ca.Scope)
	if scopeRank(scope) < 0 {
		return nil, fmt.Errorf("mcpserve: the daemon gives this client the unknown scope %q", cleanText(scope, 64))
	}
	a := &Access{Client: c, Scope: scope, log: opts.Logger}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	if opts.ReadOnly {
		a.Scope = ScopeRead
	}
	if id := deref(ca.TokenId); id != "" {
		// A token that the user gave: use it as it is.
		a.TokenID, a.TokenName = cleanText(id, 64), cleanText(deref(ca.TokenName), 64)
		return a, nil
	}
	if scope != ScopeAdmin {
		// No token and not admin: the daemon decides. Use the client as
		// it is.
		return a, nil
	}
	return a.makeEphemeral(ctx, c, opts)
}

// makeEphemeral makes the first ephemeral token and the client that uses
// it, and starts the renewal.
func (a *Access) makeEphemeral(ctx context.Context, admin *client.Client, opts AccessOptions) (*Access, error) {
	want := ScopeRun
	if opts.ReadOnly {
		want = ScopeRead
	}
	lifetime := opts.lifetime
	if lifetime <= 0 {
		lifetime = ephemeralLifetime
	}
	seconds := int64(lifetime / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	req := api.TokenCreate{
		Scope:       api.TokenScope(want),
		ExpiresIn:   ptr(seconds),
		Ephemeral:   ptr(true),
		Description: ptr(tokenDescription),
	}
	if want == ScopeRun && len(opts.Roots) > 0 {
		for _, r := range opts.Roots {
			if !filepath.IsAbs(r) && !strings.HasPrefix(r, "/") {
				return nil, fmt.Errorf("mcpserve: the root %q is not an absolute path", cleanText(r, 256))
			}
		}
		roots := slices.Clone(opts.Roots)
		req.Roots = &roots
	}
	a.admin, a.create, a.lifetime = admin, req, lifetime
	created, err := a.newToken(ctx)
	if err != nil {
		return nil, err
	}
	base := admin.HTTPClient().Transport
	if base == nil {
		base = http.DefaultTransport
	}
	host := ""
	if u, err := url.Parse(admin.BaseURL()); err == nil {
		host = u.Host
	}
	a.bearer = &bearerTransport{base: base, host: host}
	a.bearer.set(created.Value)
	copts := append([]client.Option{client.WithHTTPClient(&http.Client{Transport: a.bearer})}, opts.ClientOptions...)
	tc, err := client.New(admin.Host(), copts...)
	if err != nil {
		a.revokeAll(ctx)
		return nil, err
	}
	a.Client = tc
	a.Scope = want
	a.Ephemeral = true
	a.TokenID, a.TokenName = created.Token.Id, created.Token.Name
	a.stopCtx, a.stopCancel = context.WithCancel(context.Background())
	a.stopped = make(chan struct{})
	a.bearer.refused = a.refused
	go a.renewLoop()
	return a, nil
}

// newToken makes one ephemeral token and records its ID. The answer has
// the token value: never log it.
func (a *Access) newToken(ctx context.Context) (*api.TokenCreated, error) {
	req := a.create
	if req.Roots != nil {
		roots := slices.Clone(*req.Roots)
		req.Roots = &roots
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	req.Name = tokenNamePrefix + hex.EncodeToString(b[:])
	created, err := a.admin.CreateToken(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("make a temporary %s token: %w", req.Scope, err)
	}
	if created.Value == "" || created.Token.Id == "" {
		return nil, errors.New("make a temporary token: the daemon gave no token")
	}
	a.mu.Lock()
	a.issued = append(a.issued, created.Token.Id)
	a.mu.Unlock()
	return created, nil
}

// renewLoop makes a new ephemeral token at half of its lifetime. After a
// failure, it tries again after a tenth of the lifetime, and after one
// minute at most.
func (a *Access) renewLoop() {
	defer close(a.stopped)
	next := a.lifetime / 2
	retry := min(a.lifetime/10, time.Minute)
	for {
		t := time.NewTimer(next)
		select {
		case <-a.stopCtx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(a.stopCtx, renewTimeout)
		err := a.renew(ctx)
		cancel()
		if a.stopCtx.Err() != nil {
			return
		}
		if err != nil {
			a.log.Warn("mcp serve: cannot make a new temporary token; the server tries again", "error", cleanErr(err))
			next = retry
			continue
		}
		next = a.lifetime / 2
	}
}

// renew makes a new ephemeral token and gives it to the client. The old
// token stays until it expires, so that the requests that use it, for
// example the connection to a command, do not stop. It revokes the
// tokens before the old token: they expired.
func (a *Access) renew(ctx context.Context) error {
	a.renewMu.Lock()
	defer a.renewMu.Unlock()
	return a.renewLocked(ctx)
}

// refused is called by the transport of the client when the daemon
// refuses the header h of the ephemeral token with 401. The daemon does
// not know the token: for example, the daemon restarted and lost its
// ephemeral tokens, or the token expired while the computer was asleep.
// refused makes a new token at once, at most one time in
// minRefusedRenewal. It returns true when the request can go again with
// the current token.
func (a *Access) refused(h string) bool {
	if a.stopCtx.Err() != nil {
		return false
	}
	a.renewMu.Lock()
	defer a.renewMu.Unlock()
	if cur := a.bearer.header(); cur != h {
		// Another request made a new token already.
		return cur != ""
	}
	if !a.lastRefused.IsZero() && time.Since(a.lastRefused) < minRefusedRenewal {
		return false
	}
	a.lastRefused = time.Now()
	ctx, cancel := context.WithTimeout(a.stopCtx, renewTimeout)
	defer cancel()
	if err := a.renewLocked(ctx); err != nil {
		if a.stopCtx.Err() == nil {
			a.log.Warn("mcp serve: the daemon refused the temporary token, and the server cannot make a new one", "error", cleanErr(err))
		}
		return false
	}
	a.log.Info("mcp serve: the daemon refused the temporary token; the server made a new token")
	return a.bearer.header() != h
}

// renewLocked is renew. The caller holds renewMu.
func (a *Access) renewLocked(ctx context.Context) error {
	created, err := a.newToken(ctx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = a.admin.DeleteToken(ctx, created.Token.Id)
		return nil
	}
	a.bearer.set(created.Value)
	var old []string
	if n := len(a.issued); n > 2 {
		old = slices.Clone(a.issued[:n-2])
		a.issued = slices.Clone(a.issued[n-2:])
	}
	a.mu.Unlock()
	for _, id := range old {
		if err := a.admin.DeleteToken(ctx, id); err != nil && !client.IsNotFound(err) {
			a.log.Warn("mcp serve: cannot revoke an old temporary token", "token", id, "error", cleanErr(err))
		}
	}
	return nil
}

// Close stops the renewal and revokes the ephemeral tokens of the server.
// It does nothing for a token that the user gave. Close can be called
// more than once.
func (a *Access) Close(ctx context.Context) error {
	if a == nil || !a.Ephemeral {
		return nil
	}
	var err error
	a.once.Do(func() {
		a.stopCancel()
		<-a.stopped
		// Wait for a renewal after a refusal: its token must be in the
		// list.
		a.renewMu.Lock()
		err = a.revokeAll(ctx)
		a.renewMu.Unlock()
	})
	return err
}

// revokeAll revokes the ephemeral tokens. A token that the daemon does
// not know any more is not an error.
func (a *Access) revokeAll(ctx context.Context) error {
	a.mu.Lock()
	a.closed = true
	ids := a.issued
	a.issued = nil
	a.mu.Unlock()
	var errs []error
	for _, id := range ids {
		if err := a.admin.DeleteToken(ctx, id); err != nil && !client.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("revoke the temporary token %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// bearerTransport adds the current ephemeral token to each request to the
// daemon. The token can change while requests run.
type bearerTransport struct {
	base http.RoundTripper
	// host is the URL host of the daemon. A request to another host gets
	// no token.
	host  string
	value atomic.Pointer[string]
	// refused, when it is not nil, is called after a 401 answer to a
	// request with the Authorization header h. When it returns true, the
	// transport sends the request one more time with the current token.
	refused func(h string) bool
}

// set changes the token.
func (t *bearerTransport) set(token string) {
	h := "Bearer " + token
	t.value.Store(&h)
}

// header returns the current Authorization header, or "" when there is no
// token.
func (t *bearerTransport) header() string {
	if h := t.value.Load(); h != nil {
		return *h
	}
	return ""
}

// RoundTrip implements http.RoundTripper. It does not change req.
func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h := t.header()
	if h == "" || req.URL == nil || req.URL.Host != t.host {
		return t.base.RoundTrip(req)
	}
	resp, err := t.send(req, h, req.Body)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || t.refused == nil {
		return resp, err
	}
	// Only a request with no body, or with a body that can be read again,
	// can go again.
	again := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	if !again || req.Context().Err() != nil || !t.refused(h) {
		return resp, nil
	}
	body := req.Body
	if req.GetBody != nil && body != nil && body != http.NoBody {
		if body, err = req.GetBody(); err != nil {
			return resp, nil
		}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	return t.send(req, t.header(), body)
}

// send sends a copy of req with the Authorization header h and the body.
func (t *bearerTransport) send(req *http.Request, h string, body io.ReadCloser) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Body = body
	r.Header.Set("Authorization", h)
	return t.base.RoundTrip(r)
}

// CloseIdleConnections closes the idle connections of the transport
// below.
func (t *bearerTransport) CloseIdleConnections() {
	if ci, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		ci.CloseIdleConnections()
	}
}

// ReadTokenFile reads an API token from a file: one line with the token.
// Spaces and line breaks at the start and at the end do not count. It
// reads at most 4 KiB. The errors never have the content of the file.
func ReadTokenFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTokenFile+1))
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", err)
	}
	if len(b) > maxTokenFile {
		return "", fmt.Errorf("the token file is larger than %d bytes: it must have only the token", maxTokenFile)
	}
	return parseTokenFile(b)
}

// parseTokenFile returns the token of the content of a token file. A
// token has only visible ASCII characters.
func parseTokenFile(b []byte) (string, error) {
	s := strings.TrimSpace(string(b))
	switch {
	case s == "":
		return "", errors.New("the token file is empty")
	case len(s) > maxTokenValue:
		return "", fmt.Errorf("the token in the token file is longer than %d characters", maxTokenValue)
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f {
			return "", errors.New("the token file must have one token on one line, with only visible ASCII characters")
		}
	}
	return s, nil
}

// NewBearerToken returns a new random token for the HTTP transport: the
// prefix "mcpserve_" and 32 random bytes in base64url.
func NewBearerToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "mcpserve_" + base64.RawURLEncoding.EncodeToString(b[:]), nil
}
