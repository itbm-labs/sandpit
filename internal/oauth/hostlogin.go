package oauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/itbm/sandpit/internal/secrets"
)

// Logins on the host.
//
// A login on the host gets the tokens of a provider with no sandbox. The
// user starts it with "sandpit secret login", the API or the desktop app.
// The Manager saves the tokens in the secret store, in the global scope or
// in the scope of a sandbox. The tokens never leave the host.
//
// StartHostLogin starts a login and returns at once. The caller shows the
// HostLogin to the user and reads the result from the channel. The
// Manager does not open a browser: the client of the user does that with
// HostLogin.AuthorizeURL. There are three methods:
//
//   - browser: the Manager listens on a loopback port of the host, at the
//     port of the provider (Provider.LoopbackPorts, or a free port). It
//     listens on 127.0.0.1, and also on [::1] when the redirect host is
//     "localhost". The listener takes only a GET request of the redirect
//     path, with a loopback Host header and the state value of the login.
//     It takes one answer only. It shows a static page with no text of the
//     provider.
//   - manual: the provider shows a code in the browser, in the form
//     CODE#STATE. The user gives it to SubmitCode. The page of a provider
//     with Provider.ManualCodeOnly shows only the code. The PKCE verifier
//     binds that code to the login.
//   - device: the provider gives a user code, and the user types it on a
//     page of the provider. The Manager asks the provider at the interval
//     that the provider gives, until the user types the code or the
//     device timeout of the provider ends.
//
// In each method, the Manager exchanges the code for the tokens on the
// host, with the PKCE verifier of the login. Only a code with the state
// value of the login counts. A state value that does not match does not
// stop the login: another program of the host must not be able to stop
// it.
//
// A login ends when it completes or fails, when its time limit ends, when
// Cancel is called, when the context of StartHostLogin ends, when a new
// login of the same scope and service starts, or when Forget removes the
// sandbox of the scope. The listener closes when the login ends. The
// result channel then gets one LoginResult and closes.
//
// The new record replaces the value of the scope and the service, also an
// API key, because the user asked for the login. The Manager writes it
// with Refresher.Save, so that a refresh that runs at the same time does
// not write over it. The placeholders of the sandboxes stay: they stand
// for the current record. The caller sends the new agent files to the
// running sandboxes of the scope, and it publishes the oauth.login event.
//
// No log line, error text or page has a token, a code, a PKCE verifier, a
// state value, a device authorisation ID or a user code.

// Limits of the logins on the host.
const (
	// HostLoginTimeout is the longest time of a browser or manual login.
	// A device login stops at the device timeout of the provider.
	HostLoginTimeout = 10 * time.Minute
	// MaxHostLogins is the largest number of logins on the host at a
	// time.
	MaxHostLogins = 16
	// MaxManualCode is the largest code that SubmitCode takes. It is the
	// maxLength of the API model LoginCode.
	MaxManualCode = 4096
	// MaxCallbackQuery is the largest query of a login redirect that the
	// loopback listener reads.
	MaxCallbackQuery = 8 << 10
)

const (
	// hostRequestTimeout limits each request to the provider.
	hostRequestTimeout = 30 * time.Second
	// maxDeviceAnswer is the largest answer of a device endpoint.
	maxDeviceAnswer = 64 << 10
	// defaultDeviceInterval and maxDeviceInterval are poll intervals of
	// a device login, in seconds.
	defaultDeviceInterval = 5
	maxDeviceInterval     = 60
	// maxDeviceID is the longest device authorisation ID.
	maxDeviceID = 1024
	// maxUserCode is the longest user code of a device login.
	maxUserCode = 64
	// maxLoginCode is the longest authorisation code.
	maxLoginCode = 4096
	// maxLoginState is the longest state value that a redirect or a
	// manual code can have. The state value of a login has 43
	// characters.
	maxLoginState = 1024
	// maxErrorCode is the longest error code of a redirect.
	maxErrorCode = 256
	// maxCallbackParams is the largest number of query parameters of a
	// redirect.
	maxCallbackParams = 64
	// maxCallbackHeader is the largest request header that the loopback
	// listener reads. The browser can send the cookies of other local
	// programs, so it is larger than the query limit.
	maxCallbackHeader = 64 << 10
	// maxPollFailures is the number of device polls in a row that can
	// fail with a network error or a server error before the login fails.
	maxPollFailures = 3
	// maxListenTries is the number of free ports that a browser login
	// tries when the provider has no fixed port and [::1] is in use.
	maxListenTries = 8
	// serverCloseWait is the longest time that the end of a login waits
	// for the page of the listener.
	serverCloseWait = 2 * time.Second
	// replaceWait is the longest time that a new login waits until the
	// old login of the same scope and service closes its listener.
	replaceWait = 5 * time.Second
	// maxLoggedMismatches is the number of state mismatches of a login
	// that get an info line. The others get a debug line.
	maxLoggedMismatches = 3
)

// The errors of the logins on the host. Each one has a fixed text. A
// wrapped error adds only a service name, a method, a port, an HTTP status
// or the error code of the provider.
var (
	// ErrNoOAuthLogin tells that the credential service has no OAuth
	// provider.
	ErrNoOAuthLogin = errors.New("the service has no OAuth login")
	// ErrMethodNotSupported tells that the provider of the service has no
	// login with the method.
	ErrMethodNotSupported = errors.New("the OAuth provider of the service has no login with this method")
	// ErrHostLoginNotFound tells that no login with the ID waits. It
	// ended, it saves its record now, or it never started.
	ErrHostLoginNotFound = errors.New("no login with this ID waits on the host")
	// ErrNoCodeWanted tells that the login does not wait for a code: it
	// is not a manual login, or it already has a code.
	ErrNoCodeWanted = errors.New("the login does not wait for a code")
	// ErrManualCode tells that the code of SubmitCode does not have the
	// form CODE#STATE.
	ErrManualCode = errors.New("the code is not valid: give the full code that the page of the provider shows, in the form CODE#STATE")
	// ErrStateMismatch tells that the code has the state value of
	// another login. The login still waits.
	ErrStateMismatch = errors.New("the code is for another login: give the code of this login, or start the login again")
	// ErrLoginCancelled tells that the login was cancelled.
	ErrLoginCancelled = errors.New("the login was cancelled")
	// ErrLoginReplaced tells that a new login of the same scope and
	// service cancelled the login. It wraps ErrLoginCancelled.
	ErrLoginReplaced = fmt.Errorf("%w: a new login of the same service and scope started", ErrLoginCancelled)
	// ErrLoginTimeout tells that the login did not complete in time.
	ErrLoginTimeout = errors.New("the login did not complete in time")
	// ErrPortInUse tells that a browser login cannot listen on the
	// loopback port of the provider.
	ErrPortInUse = errors.New("the loopback port of the login is in use on the host")
	// ErrTooManyHostLogins tells that MaxHostLogins logins run.
	ErrTooManyHostLogins = errors.New("too many logins wait on the host; finish or cancel one, and try again")
	// ErrCallbackQuery tells that the query of a login redirect is not
	// valid.
	ErrCallbackQuery = errors.New("the query of the login redirect is not valid")

	errHostScope      = errors.New("the scope of a login must be global or the name of a sandbox")
	errHostService    = errors.New("the service name of the login is not valid")
	errHostLoginID    = errors.New("the login ID must be 1 to 128 letters, digits, '.', '_' or '-', and must not be the ID of a running login")
	errNoCode         = errors.New("the login redirect of the provider has no code")
	errHostAnswer     = errors.New("the token response of the OAuth provider is not valid")
	errDeviceAnswer   = errors.New("the device login answer of the OAuth provider is not valid")
	errHostLoginEnded = errors.New("the login on the host ended")
)

// exchangeSendsState names the providers whose agent sends the state value
// in the code exchange (Claude Code). A login on the host does the same.
var exchangeSendsState = map[string]bool{ProviderAnthropic: true}

// HostLoginOptions change a login on the host.
type HostLoginOptions struct {
	// ID is the ID of the login, for example the ID of its operation:
	// 1 to 128 letters, digits, '.', '_' or '-'. Empty means a new ID.
	ID string
	// Timeout is the longest time of the login. Zero means
	// HostLoginTimeout (or Options.HostLoginTimeout) for a browser or
	// manual login, and the device timeout of the provider for a device
	// login. A device login stops at the latest at the device timeout of
	// the provider.
	Timeout time.Duration
}

// hostLogin is one login on the host while it runs.
type hostLogin struct {
	// info is the HostLogin that StartHostLogin returned. It does not
	// change.
	info HostLogin
	key  recordKey
	prov Provider
	// state and verifier are the state value and the PKCE verifier of a
	// browser or manual login.
	state    string
	verifier string
	// port and path are the loopback port and the redirect path of a
	// browser login.
	port uint16
	path string
	// device is the device code of a device login.
	device deviceCodeAnswer
	// interval is the poll interval of a device login.
	interval time.Duration

	// ctx ends with the login. cancel ends it with a cause, and stop
	// releases the timer of the time limit.
	ctx    context.Context
	cancel context.CancelCauseFunc
	stop   context.CancelFunc

	// codes gets the one code of a browser or manual login. taken is set
	// when a code (or an error of the provider) came.
	codes chan hostCode
	taken atomic.Bool
	// mismatches counts the state mismatches, for the log.
	mismatches atomic.Int32

	listeners []net.Listener
	servers   []*http.Server

	result chan LoginResult
	// done is closed when the login ended and its listeners closed.
	done chan struct{}

	// committed is true when the login saves its record. forgotten is
	// true when Forget removed the sandbox of the scope while the login
	// saved its record. Guarded by Manager.hostMu.
	committed bool
	forgotten bool
}

// hostCode is the answer of a browser or manual login. reply, when not
// nil, gets the end of the login, so that the listener can show the
// right page.
type hostCode struct {
	code  string
	err   error
	reply chan error
}

// StartHostLogin starts an OAuth login on the host for the credential
// service, with the default options. See StartHostLoginWith.
func (m *Manager) StartHostLogin(ctx context.Context, scope, service string, method LoginMethod) (*HostLogin, <-chan LoginResult, error) {
	return m.StartHostLoginWith(ctx, scope, service, method, HostLoginOptions{})
}

// StartHostLoginWith starts an OAuth login on the host for the credential
// service (see the comment at the top of this file). scope is the secret
// scope of the record: "global" or the name of a sandbox. The login runs
// until it ends, also after StartHostLoginWith returns; the end of ctx
// cancels it.
//
// StartHostLoginWith returns the login and a channel that gets one
// LoginResult when the login ends. The HostLogin does not change after
// the return: LoginResult.Account has the account of a login that
// completed. A device login asks the provider for the user code before it
// returns. An error tells that the login did not start: the service has no
// OAuth login, the provider has no such method, the port is in use, or
// the provider refused the device code.
func (m *Manager) StartHostLoginWith(ctx context.Context, scope, service string, method LoginMethod, o HostLoginOptions) (*HostLogin, <-chan LoginResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !validRecordScope(scope) {
		return nil, nil, errHostScope
	}
	if !secrets.ValidName(service) {
		return nil, nil, errHostService
	}
	prov, ok := m.providers.ForService(service)
	if !ok {
		return nil, nil, fmt.Errorf("%w: service %s; set an API key with: sandpit secret set %s", ErrNoOAuthLogin, service, service)
	}
	if _, err := ParseLoginMethod(string(method)); err != nil {
		return nil, nil, err
	}
	if !prov.HasLoginMethod(method) {
		var names []string
		for _, lm := range prov.LoginMethods() {
			names = append(names, string(lm))
		}
		return nil, nil, fmt.Errorf("%w: service %s takes %s", ErrMethodNotSupported, service, strings.Join(names, ", "))
	}
	id := o.ID
	if id == "" {
		id = newHostLoginID()
	} else if !secrets.ValidName(id) {
		return nil, nil, errHostLoginID
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = m.hostTimeout
	}
	if method == LoginDevice && (o.Timeout <= 0 || prov.Device.Timeout < timeout) {
		timeout = prov.Device.Timeout
	}
	key := recordKey{scope, service}

	// A new login of the same scope and service cancels the old one.
	// Wait until its listener closes, so that the new login can take the
	// fixed port of the provider.
	m.hostMu.Lock()
	if m.hostLogins[id] != nil {
		m.hostMu.Unlock()
		return nil, nil, errHostLoginID
	}
	old := m.hostByKey[key]
	if old != nil {
		old.cancel(ErrLoginReplaced)
	} else if len(m.hostLogins) >= MaxHostLogins {
		m.hostMu.Unlock()
		return nil, nil, ErrTooManyHostLogins
	}
	m.hostMu.Unlock()
	if old != nil {
		select {
		case <-old.done:
		case <-time.After(replaceWait):
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}

	lctx, cancel := context.WithCancelCause(ctx)
	tctx, stop := context.WithTimeoutCause(lctx, timeout, ErrLoginTimeout)
	l := &hostLogin{
		info:   HostLogin{ID: id, Scope: scope, Service: service, Method: method},
		key:    key,
		prov:   prov,
		ctx:    tctx,
		cancel: cancel,
		stop:   stop,
		codes:  make(chan hostCode, 1),
		result: make(chan LoginResult, 1),
		done:   make(chan struct{}),
	}
	if d, ok := tctx.Deadline(); ok {
		l.info.ExpiresAt = d.UTC()
	}
	fail := func(err error) (*HostLogin, <-chan LoginResult, error) {
		for _, ln := range l.listeners {
			_ = ln.Close()
		}
		stop()
		cancel(errHostLoginEnded)
		return nil, nil, err
	}
	if err := m.prepareHostLogin(l); err != nil {
		return fail(err)
	}

	m.hostMu.Lock()
	if m.hostLogins[id] != nil {
		m.hostMu.Unlock()
		return fail(errHostLoginID)
	}
	if cur := m.hostByKey[key]; cur != nil {
		// Another login of the same scope and service started while
		// this one got ready. The newest login wins.
		cur.cancel(ErrLoginReplaced)
	} else if len(m.hostLogins) >= MaxHostLogins {
		m.hostMu.Unlock()
		return fail(ErrTooManyHostLogins)
	}
	m.hostLogins[id] = l
	m.hostByKey[key] = l
	m.hostMu.Unlock()

	for _, ln := range l.listeners {
		srv := &http.Server{
			Handler:           http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { m.serveRedirect(l, w, r) }),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      hostRequestTimeout + 30*time.Second,
			IdleTimeout:       30 * time.Second,
			MaxHeaderBytes:    maxCallbackHeader,
			ErrorLog:          log.New(io.Discard, "", 0),
		}
		l.servers = append(l.servers, srv)
		go func() { _ = srv.Serve(ln) }()
	}
	if l.port != 0 {
		m.log.Info("oauth: started a login on the host", "login", l.info, "port", int(l.port))
	} else {
		m.log.Info("oauth: started a login on the host", "login", l.info)
	}
	go m.runHostLogin(l)
	info := l.info
	return &info, l.result, nil
}

// prepareHostLogin gets ready the parts of the login that its method
// needs: the listener, the authorize URL or the device code.
func (m *Manager) prepareHostLogin(l *hostLogin) error {
	p := l.prov
	switch l.info.Method {
	case LoginBrowser:
		lns, port, err := listenLoopback(p)
		if err != nil {
			return err
		}
		l.listeners, l.port, l.path = lns, port, p.RedirectPaths[0]
		l.info.RedirectURI = p.RedirectURI(port)
	case LoginManual:
		l.info.RedirectURI = p.ManualRedirectURL
	case LoginDevice:
		d, err := m.startDevice(l.ctx, p)
		if err != nil {
			if l.ctx.Err() != nil {
				return loginEndCause(l.ctx)
			}
			return err
		}
		l.device = d
		l.interval = time.Duration(d.Interval) * m.pollUnit
		l.info.RedirectURI = p.Device.RedirectURI
		l.info.UserCode = d.UserCode
		l.info.VerificationURI = p.Device.VerificationURL
		return nil
	}
	var challenge string
	l.verifier, challenge = NewPKCE()
	l.state = NewState()
	u, err := p.AuthorizeURL(l.info.RedirectURI, l.state, challenge)
	if err != nil {
		return err
	}
	l.info.AuthorizeURL = u
	return nil
}

// SubmitCode gives the code of a manual login: the text CODE#STATE that
// the page of the provider shows. It checks the form and the state value,
// and returns once the login has the code. The result channel of the
// login tells if the code exchange worked. A code with the state value of
// another login gives ErrStateMismatch, and the login still waits.
//
// For a provider with Provider.ManualCodeOnly, the text can also be the
// code alone. The provider then checks the code with the PKCE verifier of
// the login.
func (m *Manager) SubmitCode(id, code string) error {
	m.hostMu.Lock()
	l := m.hostLogins[id]
	m.hostMu.Unlock()
	if l == nil || l.ctx.Err() != nil {
		return ErrHostLoginNotFound
	}
	if l.info.Method != LoginManual {
		return ErrNoCodeWanted
	}
	var c string
	if l.prov.ManualCodeOnly && !strings.Contains(code, "#") {
		bare, err := parseBareCode(code)
		if err != nil {
			return err
		}
		c = bare
	} else {
		withState, st, err := parseManualCode(code)
		if err != nil {
			return err
		}
		if !sameSecret(st, l.state) {
			m.logMismatch(l)
			return ErrStateMismatch
		}
		c = withState
	}
	if !l.taken.CompareAndSwap(false, true) {
		return ErrNoCodeWanted
	}
	// codes has room for one code, and only the first taker gets here.
	l.codes <- hostCode{code: c}
	return nil
}

// Cancel cancels the login with the ID. The result channel of the login
// then gets ErrLoginCancelled. A login that ended, or that saves its
// record now, gives ErrHostLoginNotFound.
func (m *Manager) Cancel(id string) error {
	m.hostMu.Lock()
	defer m.hostMu.Unlock()
	l := m.hostLogins[id]
	if l == nil || l.committed || l.ctx.Err() != nil {
		return ErrHostLoginNotFound
	}
	// Cancel under hostMu, so that commitHostLogin sees the cancel or
	// Cancel sees the commit.
	l.cancel(ErrLoginCancelled)
	return nil
}

// forgetHostLogins stops the logins of the secret scope of a removed
// sandbox. It cancels the logins that wait. A login that saves its record
// now cannot stop, so forgetHostLogins marks it and waits until it ends,
// at most replaceWait. The marked login then removes its record again,
// because the sandbox manager removes the secrets of the scope before it
// calls Forget. A new sandbox with the same name must not get the record.
func (m *Manager) forgetHostLogins(scope string) {
	var saving []*hostLogin
	m.hostMu.Lock()
	for _, l := range m.hostLogins {
		switch {
		case l.info.Scope != scope:
		case l.committed:
			l.forgotten = true
			saving = append(saving, l)
		default:
			l.cancel(ErrLoginCancelled)
		}
	}
	m.hostMu.Unlock()
	if len(saving) == 0 {
		return
	}
	t := time.NewTimer(replaceWait)
	defer t.Stop()
	for _, l := range saving {
		select {
		case <-l.done:
		case <-t.C:
			m.log.Warn("oauth: a login on the host for the removed sandbox did not end in time", "login", l.info)
			return
		}
	}
}

// runHostLogin waits for the end of the login and gives its result.
func (m *Manager) runHostLogin(l *hostLogin) {
	var res LoginResult
	if l.info.Method == LoginDevice {
		res = m.waitDevice(l)
	} else {
		res = m.waitCode(l)
	}
	m.endHostLogin(l, res)
}

// waitCode waits for the code of a browser or manual login, and exchanges
// it.
func (m *Manager) waitCode(l *hostLogin) LoginResult {
	select {
	case c := <-l.codes:
		err := c.err
		var tok Token
		if err == nil {
			tok, err = m.exchangeHostCode(l, c.code, l.info.RedirectURI, l.verifier, l.state)
		}
		if err == nil {
			err = m.commitHostLogin(l, tok)
		}
		if c.reply != nil {
			c.reply <- err
		}
		if err != nil {
			return LoginResult{Err: err}
		}
		return LoginResult{Account: tok.Account}
	case <-l.ctx.Done():
		return LoginResult{Err: loginEndCause(l.ctx)}
	}
}

// endHostLogin removes the login, closes its listener, and gives its
// result.
func (m *Manager) endHostLogin(l *hostLogin, res LoginResult) {
	m.hostMu.Lock()
	if m.hostLogins[l.info.ID] == l {
		delete(m.hostLogins, l.info.ID)
	}
	if m.hostByKey[l.key] == l {
		delete(m.hostByKey, l.key)
	}
	m.hostMu.Unlock()
	l.cancel(errHostLoginEnded)
	l.stop()
	if len(l.servers) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), serverCloseWait)
		for _, srv := range l.servers {
			if err := srv.Shutdown(ctx); err != nil {
				_ = srv.Close()
			}
		}
		cancel()
	}
	for _, ln := range l.listeners {
		// Serve closes the listener too. Close it here as well, so that
		// the port is free when the result comes.
		_ = ln.Close()
	}
	switch {
	case res.Err == nil:
		m.log.Info("oauth: the login on the host is complete", "login", l.info, "account", res.Account.Email)
	case errors.Is(res.Err, ErrLoginCancelled), errors.Is(res.Err, ErrLoginTimeout):
		m.log.Info("oauth: the login on the host stopped", "login", l.info, "reason", res.Err)
	default:
		m.log.Warn("oauth: the login on the host failed", "login", l.info, "error", cleanText(res.Err.Error(), maxBrowserText))
	}
	l.result <- res
	close(l.result)
	close(l.done)
}

// commitHostLogin saves the record of a login that completed, unless the
// login was cancelled. After the commit, Cancel has no effect. When Forget
// removed the sandbox of the scope during the save, the record is removed
// again and the login ends as cancelled.
func (m *Manager) commitHostLogin(l *hostLogin, tok Token) error {
	m.hostMu.Lock()
	if l.ctx.Err() != nil {
		m.hostMu.Unlock()
		return loginEndCause(l.ctx)
	}
	l.committed = true
	m.hostMu.Unlock()
	tok.Origin = OriginHost
	tok.NeedsLogin = false
	scope, service := l.info.Scope, l.info.Service
	if err := m.refresher.Save(scope, service, tok); err != nil {
		return err
	}
	m.hostMu.Lock()
	forgotten := l.forgotten
	m.hostMu.Unlock()
	if !forgotten {
		return nil
	}
	rs := m.refresher.record(scope, service)
	rs.write.Lock()
	err := m.store.Delete(scope, service)
	rs.write.Unlock()
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		m.log.Warn("oauth: cannot remove the record of a login on the host for the removed sandbox", "login", l.info,
			"error", cleanText(err.Error(), maxBrowserText))
	}
	return fmt.Errorf("%w: the sandbox was removed", ErrLoginCancelled)
}

// loginEndCause returns the reason why the context of a login ended:
// ErrLoginTimeout, ErrLoginCancelled or ErrLoginReplaced.
func loginEndCause(ctx context.Context) error {
	err := context.Cause(ctx)
	switch {
	case errors.Is(err, ErrLoginCancelled), errors.Is(err, ErrLoginTimeout):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return ErrLoginTimeout
	}
	return ErrLoginCancelled
}

// exchangeHostCode exchanges the code of the login for the tokens.
func (m *Manager) exchangeHostCode(l *hostLogin, code, redirectURI, verifier, state string) (Token, error) {
	p := l.prov
	req := TokenRequest{
		Encoding:     p.TokenEncoding,
		GrantType:    GrantAuthorizationCode,
		ClientID:     p.ClientID,
		ClientSecret: p.ClientSecret,
		Code:         code,
		RedirectURI:  redirectURI,
		CodeVerifier: verifier,
	}
	if exchangeSendsState[p.Name] {
		req.State = state
	}
	ct, body, err := req.Encode()
	if err != nil {
		return Token{}, err
	}
	ctx, cancel := context.WithTimeout(l.ctx, hostRequestTimeout)
	defer cancel()
	b, status, err := m.post(ctx, p.TokenURLs[0], ct, body, MaxTokenResponse)
	if err != nil {
		if l.ctx.Err() != nil {
			return Token{}, loginEndCause(l.ctx)
		}
		return Token{}, fmt.Errorf("send the code exchange to the OAuth provider: %w", err)
	}
	tr, perr := ParseTokenResponse(b)
	if perr == nil && tr.IsError() {
		return Token{}, providerError(tr)
	}
	if status < 200 || status > 299 {
		return Token{}, fmt.Errorf("the OAuth provider answered the code exchange with HTTP status %d", status)
	}
	if perr != nil {
		return Token{}, fmt.Errorf("%w: %w", errHostAnswer, perr)
	}
	if tr.AccessToken == "" {
		return Token{}, errHostAnswer
	}
	tok, err := TokenFromResponse(p, tr, time.Now())
	if err != nil {
		return Token{}, fmt.Errorf("%w: %w", errHostAnswer, err)
	}
	return tok, nil
}

// post sends a POST request to the provider and reads at most limit bytes
// of the answer. The text of an error has no body.
func (m *Manager) post(ctx context.Context, rawURL, contentType string, body []byte, limit int) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, 0, errors.New("the URL of the OAuth provider is not valid")
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", ContentTypeJSON)
	res, err := m.client.Do(req)
	if err != nil {
		// The text of a net/http error has the method and the URL, which
		// has no query, and no body.
		return nil, 0, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if err != nil {
		return nil, res.StatusCode, fmt.Errorf("read the answer of the OAuth provider: %w", err)
	}
	if len(b) > limit {
		return nil, res.StatusCode, ErrTooLarge
	}
	return b, res.StatusCode, nil
}

// Browser logins.

// The pages of the loopback listener. They have no text of the provider
// and no link.
const (
	pageDone   = "The login is complete|Sandpit saved the login. You can close this page."
	pageFailed = "The login did not complete|Go back to Sandpit to see the error. You can close this page."
	pageBad    = "This request is not valid|Sandpit did not use this request for the login."
	pageUsed   = "This login has an answer|Sandpit already has an answer for this login. You can close this page."
)

// writePage writes a static page of the loopback listener.
func writePage(w http.ResponseWriter, status int, page string) {
	title, text, _ := strings.Cut(page, "|")
	body := "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>Sandpit login</title></head>" +
		"<body><h1>" + title + "</h1><p>" + text + "</p></body></html>\n"
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// serveRedirect handles a request to the loopback listener of a browser
// login. It takes only a GET request of the redirect path with a loopback
// Host header, and the first answer with the state value of the login.
func (m *Manager) serveRedirect(l *hostLogin, w http.ResponseWriter, r *http.Request) {
	if !loopbackHostHeader(r.Host, l.port) {
		// A page of another site can send a request to the port with a
		// name that resolves to 127.0.0.1 (DNS rebinding).
		m.log.Debug("oauth: refused a request to the login listener with a Host header that is not a loopback address", "id", l.info.ID)
		writePage(w, http.StatusBadRequest, pageBad)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writePage(w, http.StatusMethodNotAllowed, pageBad)
		return
	}
	if r.URL.Path != l.path || r.URL.RawPath != "" {
		writePage(w, http.StatusNotFound, pageBad)
		return
	}
	q, err := parseCallbackQuery(r.URL.RawQuery)
	if err != nil {
		m.log.Debug("oauth: refused a login redirect with a query that is not valid", "id", l.info.ID)
		writePage(w, http.StatusBadRequest, pageBad)
		return
	}
	if !sameSecret(q.State, l.state) {
		m.logMismatch(l)
		writePage(w, http.StatusBadRequest, pageBad)
		return
	}
	if !l.taken.CompareAndSwap(false, true) {
		writePage(w, http.StatusConflict, pageUsed)
		return
	}
	c := hostCode{code: q.Code, reply: make(chan error, 1)}
	switch {
	case q.Error != "":
		c.err = providerError(TokenResponse{Error: q.Error})
	case q.Code == "":
		c.err = errNoCode
	}
	// codes has room for one code, and only the first taker gets here.
	l.codes <- c
	var end error
	select {
	case end = <-c.reply:
	case <-l.ctx.Done():
		// The reply comes before the end of the login, when it comes.
		select {
		case end = <-c.reply:
		default:
			end = loginEndCause(l.ctx)
		}
	case <-r.Context().Done():
		return
	}
	if end != nil {
		writePage(w, http.StatusOK, pageFailed)
		return
	}
	writePage(w, http.StatusOK, pageDone)
}

// logMismatch logs a code or redirect with the state value of another
// login. Only the first few get an info line, so that another program
// cannot fill the log.
func (m *Manager) logMismatch(l *hostLogin) {
	if l.mismatches.Add(1) <= maxLoggedMismatches {
		m.log.Info("oauth: the state value of a code for the login on the host does not match; the login still waits", "id", l.info.ID)
		return
	}
	m.log.Debug("oauth: the state value of a code for the login on the host does not match", "id", l.info.ID)
}

// sameSecret compares a value with a secret of the login. The compare
// takes the same time for each value of the same length. An empty secret
// matches nothing.
func sameSecret(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// loopbackHostHeader tells if the Host header of a request names a
// loopback address and the port of the listener.
func loopbackHostHeader(host string, port uint16) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != strconv.Itoa(int(port)) {
		return false
	}
	switch strings.ToLower(h) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// callbackQuery is the query of a login redirect.
type callbackQuery struct {
	// Code is the authorisation code.
	Code string
	// State is the state value.
	State string
	// Error is the error code of the provider, for example
	// "access_denied".
	Error string
}

// String returns a summary with no code and no state value.
func (q callbackQuery) String() string {
	return "oauth.callbackQuery{code=" + strconv.FormatBool(q.Code != "") + " state=" +
		strconv.FormatBool(q.State != "") + " error=" + cleanText(q.Error, 64) + "}"
}

// parseCallbackQuery reads the query of a login redirect. The query can
// have at most MaxCallbackQuery bytes and 64 parameters. code, state and
// error can each come one time; code and state must be visible ASCII.
// Other parameters are ignored, so error_description, which is text of
// the provider, is never read. The text of an error never quotes the
// query.
func parseCallbackQuery(raw string) (callbackQuery, error) {
	if len(raw) > MaxCallbackQuery {
		return callbackQuery{}, ErrCallbackQuery
	}
	vals, err := url.ParseQuery(raw)
	if err != nil || len(vals) > maxCallbackParams {
		return callbackQuery{}, ErrCallbackQuery
	}
	get := func(k string, max int) (string, error) {
		v := vals[k]
		switch {
		case len(v) == 0:
			return "", nil
		case len(v) > 1:
			return "", fmt.Errorf("%w: %s", ErrCallbackQuery, k)
		case len(v[0]) > max || !visibleASCII(v[0]):
			return "", fmt.Errorf("%w: %s", ErrCallbackQuery, k)
		}
		return v[0], nil
	}
	var q callbackQuery
	if q.Code, err = get("code", maxLoginCode); err != nil {
		return callbackQuery{}, err
	}
	if q.State, err = get("state", maxLoginState); err != nil {
		return callbackQuery{}, err
	}
	if q.Error, err = get("error", maxErrorCode); err != nil {
		return callbackQuery{}, err
	}
	return q, nil
}

// parseManualCode reads the code of a manual login: CODE#STATE, with at
// most MaxManualCode bytes. Spaces and line ends around it are removed.
// The code and the state value must be visible ASCII with no '#'. The
// text of an error never quotes the input.
func parseManualCode(s string) (code, state string, err error) {
	if len(s) > MaxManualCode || !utf8.ValidString(s) {
		return "", "", ErrManualCode
	}
	code, state, ok := strings.Cut(strings.TrimSpace(s), "#")
	if !ok || code == "" || state == "" || len(state) > maxLoginState || strings.Contains(state, "#") ||
		!visibleASCII(code) || !visibleASCII(state) {
		return "", "", ErrManualCode
	}
	return code, state, nil
}

// errBareCode is the error of a code that parseBareCode refuses. It is
// ErrManualCode (errors.Is), with a text that does not ask for a state
// value.
var errBareCode error = bareCodeError{}

// bareCodeError is the type of errBareCode.
type bareCodeError struct{}

func (bareCodeError) Error() string {
	return "the code is not valid: give the full code that the page of the provider shows"
}

// Is makes errors.Is(errBareCode, ErrManualCode) true.
func (bareCodeError) Is(target error) bool { return target == ErrManualCode }

// parseBareCode reads the code of a manual login of a provider whose page
// shows only the code, with at most MaxManualCode bytes. Spaces and line
// ends around it are removed. The code must be visible ASCII with no '#'.
// The text of an error never quotes the input.
func parseBareCode(s string) (string, error) {
	if len(s) > MaxManualCode || !utf8.ValidString(s) {
		return "", errBareCode
	}
	code := strings.TrimSpace(s)
	if code == "" || len(code) > maxLoginCode || strings.Contains(code, "#") || !visibleASCII(code) {
		return "", errBareCode
	}
	return code, nil
}

// errPortBusy tells that the loopback port cannot be used.
var errPortBusy = errors.New("the port is in use")

// listenLoopback listens on the loopback port of a browser login of the
// provider. It tries the fixed ports of the provider in order, or a free
// port. It listens on 127.0.0.1, and also on [::1] when the redirect host
// is "localhost" or "[::1]". When [::1] is in use, another program could
// get the redirect, so the port counts as in use. A host with no IPv6
// loopback address listens only on 127.0.0.1; its browser cannot reach
// [::1] either.
func listenLoopback(p Provider) ([]net.Listener, uint16, error) {
	v4 := p.LoopbackHost != "[::1]"
	v6 := p.LoopbackHost != "127.0.0.1"
	ports := p.LoopbackPorts
	if len(ports) == 0 {
		ports = make([]uint16, maxListenTries)
	}
	for _, port := range ports {
		lns, got, err := listenPair(port, v4, v6, !v4)
		if err == nil {
			return lns, got, nil
		}
		if !errors.Is(err, errPortBusy) {
			return nil, 0, fmt.Errorf("listen on a loopback port for the login: %w", err)
		}
	}
	if len(p.LoopbackPorts) == 0 {
		return nil, 0, fmt.Errorf("%w: Sandpit found no free port; log in with another method", ErrPortInUse)
	}
	var names []string
	for _, port := range p.LoopbackPorts {
		names = append(names, strconv.Itoa(int(port)))
	}
	return nil, 0, fmt.Errorf("%w: port %s; stop the program that uses the port, or log in with another method",
		ErrPortInUse, strings.Join(names, " or "))
}

// listenPair listens on the port of 127.0.0.1 (v4) and of [::1] (v6).
// Port 0 takes a free port. need6 makes a failure on [::1] an error.
func listenPair(port uint16, v4, v6, need6 bool) ([]net.Listener, uint16, error) {
	var lns []net.Listener
	closeAll := func() {
		for _, ln := range lns {
			_ = ln.Close()
		}
	}
	if v4 {
		ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
		if err != nil {
			if port != 0 || portBusy(err) {
				return nil, 0, fmt.Errorf("%w: %w", errPortBusy, err)
			}
			return nil, 0, err
		}
		lns = append(lns, ln)
		port = uint16(ln.Addr().(*net.TCPAddr).Port)
	}
	if v6 {
		ln, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(int(port))))
		switch {
		case err == nil:
			lns = append(lns, ln)
			port = uint16(ln.Addr().(*net.TCPAddr).Port)
		case portBusy(err) || need6:
			closeAll()
			return nil, 0, fmt.Errorf("%w: %w", errPortBusy, err)
		}
	}
	return lns, port, nil
}

// portBusy tells if a listen error tells that another program has the
// port, or that the system keeps the port (Windows).
func portBusy(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, syscall.EACCES) {
		return true
	}
	var errno syscall.Errno
	// WSAEADDRINUSE and WSAEACCES of Windows. No other system has these
	// numbers.
	return errors.As(err, &errno) && (errno == 10048 || errno == 10013)
}

// newHostLoginID returns a new login ID.
func newHostLoginID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // crypto/rand.Read never fails.
	return "login-" + hex.EncodeToString(b)
}

// Device logins.

// deviceCodeAnswer is the answer of the user code endpoint of a device
// login. ID and UserCode are secrets of the login: never log them.
type deviceCodeAnswer struct {
	// ID is the device authorisation ID.
	ID string
	// UserCode is the code that the user types on the verification page.
	UserCode string
	// Interval is the poll interval in seconds, from 1 to
	// maxDeviceInterval.
	Interval int
}

// String returns a summary with no ID and no user code.
func (d deviceCodeAnswer) String() string {
	return "oauth.deviceCodeAnswer{interval=" + strconv.Itoa(d.Interval) + "}"
}

// deviceTokenAnswer is the answer of the token endpoint of a device login
// after the user typed the code. All fields are secrets.
type deviceTokenAnswer struct {
	Code     string
	Verifier string
}

// String returns a text with no secret.
func (deviceTokenAnswer) String() string { return "oauth.deviceTokenAnswer{}" }

// deviceField returns errDeviceAnswer for the field name. name is always
// a constant of this package.
func deviceField(name string) error { return fmt.Errorf("%w: %s", errDeviceAnswer, name) }

// deviceString reads the string member k of o: 1 to max visible ASCII
// characters. ok is false when o has no such member or it is null.
func deviceString(o object, k string, max int) (s string, ok bool, err error) {
	raw, has := o.values[k]
	if !has || jsonKind(raw) == '0' {
		return "", false, nil
	}
	if jsonKind(raw) != 's' || json.Unmarshal(raw, &s) != nil || s == "" || len(s) > max || !visibleASCII(s) {
		return "", false, deviceField(k)
	}
	return s, true, nil
}

// parseDeviceCodeAnswer reads the answer of the user code endpoint:
// {"device_auth_id", "user_code" (or "usercode"), "interval"}. The answer
// is a JSON object of at most 64 KiB with no duplicate keys. interval is
// a number or a string of digits; it is set to 5 seconds when it is
// missing or zero, and kept from 1 to 60 seconds. The text of an error
// never quotes the answer.
func parseDeviceCodeAnswer(b []byte) (deviceCodeAnswer, error) {
	if len(b) > maxDeviceAnswer {
		return deviceCodeAnswer{}, ErrTooLarge
	}
	o, err := readObject(b)
	if err != nil {
		return deviceCodeAnswer{}, fmt.Errorf("%w: %w", errDeviceAnswer, err)
	}
	var d deviceCodeAnswer
	var ok bool
	if d.ID, ok, err = deviceString(o, "device_auth_id", maxDeviceID); err != nil || !ok {
		return deviceCodeAnswer{}, deviceField("device_auth_id")
	}
	code, ok1, err := deviceString(o, "user_code", maxUserCode)
	if err != nil {
		return deviceCodeAnswer{}, err
	}
	alt, ok2, err := deviceString(o, "usercode", maxUserCode)
	if err != nil {
		return deviceCodeAnswer{}, err
	}
	switch {
	case ok1 && ok2, !ok1 && !ok2:
		return deviceCodeAnswer{}, deviceField("user_code")
	case ok1:
		d.UserCode = code
	default:
		d.UserCode = alt
	}
	raw := o.values["interval"]
	var text string
	if jsonKind(raw) == 's' && json.Unmarshal(raw, &text) == nil {
		// Codex removes the spaces around the number.
		if t, err := json.Marshal(strings.TrimSpace(text)); err == nil {
			raw = t
		}
	}
	secs, err := lifetime("interval", raw)
	if err != nil {
		return deviceCodeAnswer{}, deviceField("interval")
	}
	switch {
	case secs == 0:
		d.Interval = defaultDeviceInterval
	case secs > maxDeviceInterval:
		d.Interval = maxDeviceInterval
	default:
		d.Interval = int(secs)
	}
	return d, nil
}

// parseDeviceTokenAnswer reads the answer of the token endpoint of a
// device login after the user typed the code: {"authorization_code",
// "code_verifier", "code_challenge"}. The verifier must be a valid PKCE
// verifier. The code exchange sends only the verifier, as Codex does, and
// the provider checks it against the challenge that the provider keeps.
// So the challenge of the answer is ignored: a check of it can only stop a
// login that the provider accepts. The text of an error never quotes the
// answer.
func parseDeviceTokenAnswer(b []byte) (deviceTokenAnswer, error) {
	if len(b) > maxDeviceAnswer {
		return deviceTokenAnswer{}, ErrTooLarge
	}
	o, err := readObject(b)
	if err != nil {
		return deviceTokenAnswer{}, fmt.Errorf("%w: %w", errDeviceAnswer, err)
	}
	var d deviceTokenAnswer
	var ok bool
	if d.Code, ok, err = deviceString(o, "authorization_code", maxLoginCode); err != nil || !ok {
		return deviceTokenAnswer{}, deviceField("authorization_code")
	}
	if d.Verifier, ok, err = deviceString(o, "code_verifier", MaxVerifierLen); err != nil || !ok || !ValidVerifier(d.Verifier) {
		return deviceTokenAnswer{}, deviceField("code_verifier")
	}
	return d, nil
}

// startDevice asks the provider for the user code of a device login.
func (m *Manager) startDevice(ctx context.Context, p Provider) (deviceCodeAnswer, error) {
	body, err := json.Marshal(struct {
		ClientID string `json:"client_id"`
	}{p.ClientID})
	if err != nil {
		return deviceCodeAnswer{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, hostRequestTimeout)
	defer cancel()
	b, status, err := m.post(rctx, p.Device.UserCodeURL, ContentTypeJSON, body, maxDeviceAnswer)
	switch {
	case err != nil:
		return deviceCodeAnswer{}, fmt.Errorf("ask the OAuth provider for a device code: %w", err)
	case status == http.StatusNotFound:
		return deviceCodeAnswer{}, errors.New("the OAuth provider has no device login for this client; log in with the browser method")
	case status < 200 || status > 299:
		return deviceCodeAnswer{}, fmt.Errorf("the OAuth provider answered the device code request with HTTP status %d", status)
	}
	return parseDeviceCodeAnswer(b)
}

// pollResult is the outcome of one poll of a device login.
type pollResult int

const (
	// pollFailed: the login fails.
	pollFailed pollResult = iota
	// pollPending: the user did not type the code yet.
	pollPending
	// pollSlowDown: the provider asks for a longer interval.
	pollSlowDown
	// pollRetry: a network error or a server error; try again.
	pollRetry
	// pollReady: the answer has the code.
	pollReady
)

// pollDevice asks the provider once if the user typed the code.
func (m *Manager) pollDevice(l *hostLogin) (deviceTokenAnswer, pollResult, error) {
	body, err := json.Marshal(struct {
		ID       string `json:"device_auth_id"`
		UserCode string `json:"user_code"`
	}{l.device.ID, l.device.UserCode})
	if err != nil {
		return deviceTokenAnswer{}, pollFailed, err
	}
	ctx, cancel := context.WithTimeout(l.ctx, hostRequestTimeout)
	defer cancel()
	b, status, err := m.post(ctx, l.prov.Device.TokenURL, ContentTypeJSON, body, maxDeviceAnswer)
	switch {
	case err != nil && status == 0:
		return deviceTokenAnswer{}, pollRetry, fmt.Errorf("ask the OAuth provider for the device login: %w", err)
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return deviceTokenAnswer{}, pollPending, nil
	case status == http.StatusTooManyRequests:
		return deviceTokenAnswer{}, pollSlowDown, nil
	case status >= 500:
		return deviceTokenAnswer{}, pollRetry, fmt.Errorf("the OAuth provider answered the device login with HTTP status %d", status)
	case status < 200 || status > 299:
		return deviceTokenAnswer{}, pollFailed, fmt.Errorf("the OAuth provider refused the device login with HTTP status %d", status)
	case err != nil:
		return deviceTokenAnswer{}, pollFailed, err
	}
	d, err := parseDeviceTokenAnswer(b)
	if err != nil {
		return deviceTokenAnswer{}, pollFailed, err
	}
	return d, pollReady, nil
}

// waitDevice polls the provider until the user typed the code of the
// device login, and exchanges the code.
func (m *Manager) waitDevice(l *hostLogin) LoginResult {
	interval := l.interval
	failures := 0
	t := time.NewTimer(interval)
	defer t.Stop()
	for {
		select {
		case <-l.ctx.Done():
			return LoginResult{Err: loginEndCause(l.ctx)}
		case <-t.C:
		}
		d, res, err := m.pollDevice(l)
		if l.ctx.Err() != nil {
			return LoginResult{Err: loginEndCause(l.ctx)}
		}
		switch res {
		case pollPending:
			failures = 0
		case pollSlowDown:
			interval = min(2*interval, maxDeviceInterval*m.pollUnit)
		case pollRetry:
			failures++
			if failures > maxPollFailures {
				return LoginResult{Err: err}
			}
			m.log.Debug("oauth: a poll of the device login failed; Sandpit tries again", "id", l.info.ID,
				"error", cleanText(err.Error(), maxBrowserText))
		case pollReady:
			tok, err := m.exchangeHostCode(l, d.Code, l.prov.Device.RedirectURI, d.Verifier, "")
			if err == nil {
				err = m.commitHostLogin(l, tok)
			}
			if err != nil {
				return LoginResult{Err: err}
			}
			return LoginResult{Account: tok.Account}
		default:
			return LoginResult{Err: err}
		}
		t.Reset(interval)
	}
}
