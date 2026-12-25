package oauth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/hostopen"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The OAuth manager of the daemon.
//
// A Manager holds the placeholder State, the Refresher, the Proxy of the
// gateway, the providers and the guest logins. The daemon makes one
// Manager and gives it to the other parts:
//
//   - The sandbox manager gets the Manager itself as its OAuth hooks
//     (GuestTokens, Placeholders, HandleBrowser and Forget, and
//     SandboxStopped when a sandbox stops).
//   - The credential injector gets InjectorHooks.
//   - The gateway gets Proxy for the OAuth endpoints.
//
// HandleBrowser handles a URL from the BROWSER shim of a sandbox. It runs
// Decide (the URL checks, the rate limit and the network policy). Then:
//
//   - A URL that Decide denies does not open.
//   - A URL that needs an approval opens only when the user allows it. An
//     allow with the scope "sandbox" allows later URLs to the same host
//     from the sandbox, until the sandbox stops.
//   - For a login URL with a loopback redirect, the Manager first opens
//     the redirect forward (see startGuestLogin). When that fails, the
//     URL does not open.
//   - The Manager opens the canonical URL with the opener (package
//     hostopen and the setting oauth.open_command). When the opener
//     fails, for example on a host with no desktop, the result is "not
//     opened". The redirect forward then stays open, so that the user can
//     open the URL by hand.
//
// Each case publishes an oauth.browser event. The event has the full URL
// only for a login URL that did not open, so that the desktop app can
// open it. The log has only the host and the path of the URL.
//
// The Manager also runs the logins on the host (StartHostLogin,
// SubmitCode and Cancel; see hostlogin.go). The API server starts them
// for "sandpit secret login" and the desktop app.

// openTimeout limits the opener. The opener of package hostopen waits up
// to hostopen.DefaultWait for each program that it tries.
const openTimeout = 30 * time.Second

// maxQuietSandboxes is the number of sandboxes in the record of the
// rate-limit events after which the record removes the old entries.
const maxQuietSandboxes = 1024

// Messages of HandleBrowser to the guest. None has the query of the URL.
const (
	msgOpenedLogin  = "Sandpit opened the login page in the browser of the host."
	msgOpened       = "Sandpit opened the URL in the browser of the host."
	msgNotOpened    = "Sandpit could not open a browser on the host. Open the URL of the page in a browser on the host."
	msgUserDenied   = "The user did not allow the URL, or did not answer in time."
	msgTooMany      = "Too many approvals wait for this sandbox. Try again later."
	msgAskFailed    = "Sandpit could not ask the user about the URL."
	msgRedirect     = "Sandpit did not open the login URL, because it could not forward the login redirect to the sandbox: "
	msgInvalidInput = "Sandpit did not open the URL, because the request is not valid."
	// msgHostLogin and the command are the end of a message for a login page
	// that did not open.
	msgHostLogin = " Log in on the host instead, then exit the agent and start it again. Command for the host: "
)

// BrowserApprover asks the user before the daemon opens a URL from a
// sandbox. *approvals.Manager satisfies it.
type BrowserApprover interface {
	// AskBrowser holds the caller until the user answers. It returns
	// true for an allow, and the scope of the answer.
	AskBrowser(ctx context.Context, req approvals.Request) (bool, string, error)
}

// Options configure NewManager.
type Options struct {
	// Store keeps the OAuth records. It is required.
	Store secrets.Store
	// State keeps the placeholders of the guests. It is required.
	State *State
	// Refresher refreshes the records. Nil means a new Refresher with
	// Store, Providers, HTTPClient, Bus and Logger.
	Refresher *Refresher
	// Providers are the OAuth providers. Nil means the built-in providers.
	Providers ProviderList
	// HTTPClient sends the refresh requests of a new Refresher. The daemon
	// gives a client that uses its upstream proxy and CA settings.
	HTTPClient *http.Client
	// Bus gets the oauth.browser, oauth.login and oauth.refresh events.
	// Nil means no events.
	Bus *events.Bus
	// Policy is the network policy for the BROWSER URLs. With no policy,
	// HandleBrowser opens no URL.
	Policy PolicyDecider
	// Approvals asks the user about a URL that is not a login URL. Nil
	// means that approvals are off for BROWSER URLs.
	Approvals BrowserApprover
	// Settings gives the current settings: approvals.enabled,
	// oauth.open_command, credentials.only_injected and
	// credentials.own_key_hosts. Nil means the default settings.
	Settings func() config.Settings
	// Opener opens a canonical URL on the host. Nil means package
	// hostopen with the setting oauth.open_command. Tests give a fake.
	Opener func(ctx context.Context, u *url.URL) error
	// Redirector opens the redirect forward of a login in a sandbox. The
	// sandbox manager implements it. Nil means that no login URL with a
	// loopback redirect opens.
	Redirector Redirector
	// AgentFiles sends the agent files of the sandbox to its guest after
	// a login of the guest (sandbox.Manager.PushAgentFiles). Nil means no
	// push.
	AgentFiles func(ctx context.Context, sandbox string) error
	// Logger gets a line for each BROWSER URL, each redirect forward and
	// each login. Nil means no log.
	Logger *slog.Logger
	// LoginTimeout and LoginGrace change GuestLoginTimeout and
	// GuestLoginGrace, for tests. Zero means the constant.
	LoginTimeout time.Duration
	LoginGrace   time.Duration
	// HostLoginTimeout changes HostLoginTimeout, the time limit of a
	// browser or manual login on the host. Zero means the constant.
	HostLoginTimeout time.Duration
}

// Manager is the OAuth manager of the daemon (see the comment at the top
// of this file). It is safe for use by more than one goroutine.
type Manager struct {
	store      secrets.Store
	state      *State
	refresher  *Refresher
	proxy      *Proxy
	providers  ProviderList
	bus        *events.Bus
	policy     PolicyDecider
	approver   BrowserApprover
	settings   func() config.Settings
	opener     func(ctx context.Context, u *url.URL) error
	redirector Redirector
	agentFiles func(ctx context.Context, sandbox string) error
	log        *slog.Logger

	limiter *BrowserLimiter
	grants  BrowserGrants

	loginTimeout time.Duration
	loginGrace   time.Duration
	loginMu      sync.Mutex
	logins       map[string]map[uint16]*guestLogin

	// mintMu serialises the first generation of placeholders of
	// GuestTokens, so that two starts at the same time make one.
	mintMu sync.Mutex

	// quietMu guards quiet: the time of the last rate-limit event of each
	// sandbox. A sandbox gets at most one such event in each
	// BrowserRateWindow, so that a guest cannot fill the event history.
	quietMu sync.Mutex
	quiet   map[string]time.Time

	// client sends the requests of the logins on the host. It never
	// follows a redirect.
	client *http.Client
	// hostTimeout is the time limit of a browser or manual login on the
	// host.
	hostTimeout time.Duration
	// pollUnit is the unit of the poll interval of a device login: one
	// second, or less in tests.
	pollUnit time.Duration
	// hostMu guards hostLogins (by ID) and hostByKey (by scope and
	// service), the logins on the host that run.
	hostMu     sync.Mutex
	hostLogins map[string]*hostLogin
	hostByKey  map[recordKey]*hostLogin
}

// NewManager returns a Manager. It checks the providers, and makes the
// Refresher and the Proxy.
func NewManager(o Options) (*Manager, error) {
	if o.Store == nil {
		return nil, errors.New("oauth: a Manager needs a secret store")
	}
	if o.State == nil {
		return nil, errors.New("oauth: a Manager needs a placeholder State")
	}
	providers := o.Providers
	if providers == nil {
		providers = Providers()
	}
	if err := providers.Validate(); err != nil {
		return nil, err
	}
	m := &Manager{
		store:        o.Store,
		state:        o.State,
		providers:    providers,
		bus:          o.Bus,
		policy:       o.Policy,
		approver:     o.Approvals,
		settings:     o.Settings,
		opener:       o.Opener,
		redirector:   o.Redirector,
		agentFiles:   o.AgentFiles,
		log:          o.Logger,
		limiter:      NewBrowserLimiter(),
		loginTimeout: o.LoginTimeout,
		loginGrace:   o.LoginGrace,
		logins:       make(map[string]map[uint16]*guestLogin),
		quiet:        make(map[string]time.Time),
		hostTimeout:  o.HostLoginTimeout,
		pollUnit:     time.Second,
		hostLogins:   make(map[string]*hostLogin),
		hostByKey:    make(map[recordKey]*hostLogin),
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	if m.settings == nil {
		m.settings = config.Defaults
	}
	if m.loginTimeout <= 0 {
		m.loginTimeout = GuestLoginTimeout
	}
	if m.loginGrace <= 0 {
		m.loginGrace = GuestLoginGrace
	}
	if m.hostTimeout <= 0 {
		m.hostTimeout = HostLoginTimeout
	}
	// A copy of the client, so that the redirect rule does not change the
	// client of the caller.
	m.client = &http.Client{Transport: http.DefaultTransport}
	if o.HTTPClient != nil {
		cp := *o.HTTPClient
		m.client = &cp
	}
	m.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if m.opener == nil {
		m.opener = m.hostOpen
	}
	m.refresher = o.Refresher
	if m.refresher == nil {
		r, err := NewRefresher(RefresherOptions{
			Store: o.Store, Providers: providers, HTTPClient: o.HTTPClient, Bus: o.Bus, Logger: o.Logger,
		})
		if err != nil {
			return nil, err
		}
		m.refresher = r
	}
	px, err := NewProxy(ProxyOptions{
		Refresher:    m.refresher,
		State:        o.State,
		Providers:    providers,
		Bus:          o.Bus,
		Logger:       o.Logger,
		OnGuestLogin: m.guestLoginDone,
		Settings:     m.settings,
	})
	if err != nil {
		return nil, err
	}
	m.proxy = px
	return m, nil
}

// Proxy returns the OAuth endpoints of the gateway
// (gateway.Options.OAuth).
func (m *Manager) Proxy() *Proxy { return m.proxy }

// Refresher returns the Refresher of the Manager.
func (m *Manager) Refresher() *Refresher { return m.refresher }

// State returns the placeholder State of the Manager.
func (m *Manager) State() *State { return m.state }

// hostOpen opens the URL with package hostopen and the setting
// oauth.open_command.
func (m *Manager) hostOpen(ctx context.Context, u *url.URL) error {
	o := hostopen.Opener{Command: m.settings().OAuth.OpenCommand, Logger: m.log}
	return o.Open(ctx, u)
}

// HandleBrowser checks a URL that a program of a sandbox opened with the
// BROWSER shim, and opens it on the host when the checks pass (see the
// comment at the top of this file). It holds the caller while an approval
// waits. The end of ctx ends the approval and the open. The message of
// the result never has the query of the URL.
func (m *Manager) HandleBrowser(ctx context.Context, r BrowserRequest) BrowserResult {
	if !secrets.ValidName(r.Sandbox) || r.Sandbox == secrets.ScopeGlobal {
		return BrowserResult{Message: msgInvalidInput}
	}
	s := m.settings()
	d := Decide(ctx, BrowserInput{
		Request:   r,
		Providers: m.providers,
		Policy:    m.policy,
		Approvals: m.approver != nil && s.Approvals.Enabled,
		Limiter:   m.limiter,
		Grants:    &m.grants,
		Keys:      s.Credentials,
	})
	if d.Login && len(d.Authorize.UnknownScopes) > 0 {
		// A new version of the agent asks for a new scope. The login goes
		// on. The provider table needs the scope (scripts/oauth-drift.sh).
		m.log.Warn("oauth: the login URL of the sandbox asks for scopes that Sandpit does not know", "sandbox", r.Sandbox,
			"provider", d.Authorize.Provider, "scopes", cleanText(strings.Join(d.Authorize.UnknownScopes, " "), maxBrowserText))
	}
	switch d.Action {
	case BrowserActionOpen:
	case BrowserActionAsk:
		if res, ok := m.ask(ctx, r, &d); !ok {
			res.Message += m.hostLoginHint(r.Sandbox, d)
			return res
		}
	default:
		m.finish(r.Sandbox, d, events.OAuthBrowserDenied)
		return BrowserResult{Message: d.Reason + m.hostLoginHint(r.Sandbox, d)}
	}
	if d.Login && !d.Authorize.Manual {
		if err := m.startGuestLogin(ctx, r.Sandbox, d.Authorize); err != nil {
			// The event and the log get the error. It can name another
			// sandbox, so the guest gets a short reason only.
			d.Reason = msgRedirect + cleanText(err.Error(), maxBrowserText)
			m.finish(r.Sandbox, d, events.OAuthBrowserDenied)
			return BrowserResult{Message: msgRedirect + redirectReason(ctx, err, d.Authorize.RedirectPort) + "." + m.hostLoginHint(r.Sandbox, d)}
		}
	}
	octx, cancel := context.WithTimeout(ctx, openTimeout)
	err := m.opener(octx, d.URL)
	cancel()
	if err != nil {
		// The errors of the opener have no query of the URL.
		m.log.Warn("oauth: cannot open the URL of the sandbox on the host", "sandbox", r.Sandbox,
			"host", d.Host, "path", d.Path, "error", cleanText(err.Error(), maxBrowserText))
		d.Reason = msgNotOpened
		m.finish(r.Sandbox, d, events.OAuthBrowserNotOpened)
		return BrowserResult{Message: msgNotOpened}
	}
	msg := msgOpened
	if d.Login {
		msg = msgOpenedLogin
	}
	m.finish(r.Sandbox, d, events.OAuthBrowserOpened)
	return BrowserResult{Opened: true, Message: msg}
}

// hostLoginHint returns the end of a message to the guest for a login page
// that did not open: the command for a login on the host. It is empty when
// the URL is not a login page of a service of the sandbox, and when the
// sandbox sends too many URLs. The command has the sandbox name when the
// sandbox has its own secret for the service, because a global login has
// no effect then.
func (m *Manager) hostLoginHint(sandbox string, d BrowserDecision) string {
	if d.Service == "" || d.Reason == reasonRateLimit {
		return ""
	}
	hint := msgHostLogin + "sandpit secret login " + d.Service
	if scope, err := m.proxy.recordScope(sandbox, d.Service); scope == sandbox && (err == nil || errors.Is(err, ErrNotOAuth)) {
		hint += " --sandbox " + sandbox
	}
	return hint
}

// redirectReason returns the reason for the guest when the redirect
// forward of a login did not open. The errors of this package have fixed
// texts. Another error, for example from the sandbox manager, gets a
// short text, because it can name another sandbox.
func redirectReason(ctx context.Context, err error, port uint16) string {
	switch {
	case errors.Is(err, ErrTooManyLogins), errors.Is(err, ErrNoRedirector), errors.Is(err, errLoginEnded):
		return err.Error()
	case ctx.Err() != nil:
		return "the request ended before the forward opened"
	}
	return "the host port " + strconv.Itoa(int(port)) + " is in use, or the sandbox cannot forward it now"
}

// ask asks the user about the URL of d with a browser approval. It
// returns true when the user allows the URL. Else it returns the result
// for the guest, and it has published the event. An allow with the scope
// "sandbox" allows the host of the URL for the sandbox.
func (m *Manager) ask(ctx context.Context, r BrowserRequest, d *BrowserDecision) (BrowserResult, bool) {
	m.publish(r.Sandbox, d.Event(r.Sandbox, events.OAuthBrowserAsked))
	m.log.Info("oauth: asks the user about a URL of the sandbox", "sandbox", r.Sandbox, "decision", *d)
	req := approvals.Request{
		Sandbox: r.Sandbox,
		Browser: &approvals.BrowserRequest{URL: d.URL.String(), Login: d.Login},
	}
	if r.Process != (approvals.ProcessInfo{}) {
		p := r.Process
		req.Process = &p
	}
	ok, scope, err := m.approver.AskBrowser(ctx, req)
	switch {
	case errors.Is(err, approvals.ErrTooManyPending):
		d.Reason = msgTooMany
	case err != nil && ctx.Err() != nil:
		d.Reason = msgUserDenied
	case err != nil:
		m.log.Warn("oauth: cannot ask the user about a URL of the sandbox", "sandbox", r.Sandbox, "error", err)
		d.Reason = msgAskFailed
	case !ok:
		d.Reason = msgUserDenied
	}
	if err != nil || !ok {
		m.finish(r.Sandbox, *d, events.OAuthBrowserDenied)
		return BrowserResult{Message: d.Reason}, false
	}
	if scope == approvals.ScopeSandbox {
		if !m.grants.Grant(r.Sandbox, d.Host) {
			m.log.Info("oauth: the sandbox has the most browser grants; the next URL to the host asks again", "sandbox", r.Sandbox,
				"host", d.Host, "limit", MaxBrowserGrants)
		}
	}
	d.Reason = "The user allowed the URL."
	return BrowserResult{}, true
}

// finish logs the outcome of a BROWSER URL and publishes its event. A
// sandbox over the rate limit gets one event and one info line in each
// BrowserRateWindow; the other URLs get a debug line only.
func (m *Manager) finish(sandbox string, d BrowserDecision, outcome string) {
	if d.Reason == reasonRateLimit && !m.loud(sandbox) {
		m.log.Debug("oauth: a URL of the sandbox is over the rate limit", "sandbox", sandbox, "decision", d)
		return
	}
	m.log.Info("oauth: a URL from the BROWSER shim of the sandbox", "sandbox", sandbox, "outcome", outcome, "decision", d)
	m.publish(sandbox, d.Event(sandbox, outcome))
}

// loud tells if a rate-limit event of the sandbox can go out now, and
// records it.
func (m *Manager) loud(sandbox string) bool {
	m.quietMu.Lock()
	defer m.quietMu.Unlock()
	now := time.Now()
	if last, ok := m.quiet[sandbox]; ok && now.Sub(last) < BrowserRateWindow && !now.Before(last) {
		return false
	}
	if len(m.quiet) >= maxQuietSandboxes {
		for k, t := range m.quiet {
			if now.Sub(t) >= BrowserRateWindow {
				delete(m.quiet, k)
			}
		}
		if len(m.quiet) >= maxQuietSandboxes {
			clear(m.quiet)
		}
	}
	m.quiet[sandbox] = now
	return true
}

// publish sends an oauth.browser event.
func (m *Manager) publish(sandbox string, ev events.OAuthBrowser) {
	if m.bus == nil {
		return
	}
	m.bus.Publish(events.Event{Type: events.TypeOAuthBrowser, Sandbox: sandbox, Data: ev})
}

// GuestTokens returns the placeholder tokens of the sandbox for the
// credential service. ok is false when the service has no OAuth provider,
// or when neither the secret scope of the sandbox nor the global scope has
// an OAuth record for the service.
//
// When the sandbox already has placeholders for the service, GuestTokens
// returns them, with the expiry time, the scopes and the account of the
// current record. It makes a new generation only when the sandbox has
// none. An agent that refreshed or logged in keeps its own file, and the
// state keeps only Generations generations, so a new generation at each
// start would make such a file stop working.
func (m *Manager) GuestTokens(sandbox, service string) (GuestTokens, bool, error) {
	prov, ok := m.providers.ForService(service)
	if !ok || !secrets.ValidName(sandbox) || sandbox == secrets.ScopeGlobal {
		return GuestTokens{}, false, nil
	}
	scope, err := m.proxy.recordScope(sandbox, service)
	if errors.Is(err, secrets.ErrNotFound) || errors.Is(err, ErrNotOAuth) {
		return GuestTokens{}, false, nil
	}
	if err != nil {
		return GuestTokens{}, false, err
	}
	tok, err := m.refresher.Load(scope, service)
	if errors.Is(err, secrets.ErrNotFound) || errors.Is(err, ErrNotOAuth) {
		return GuestTokens{}, false, nil
	}
	if err != nil {
		return GuestTokens{}, false, err
	}
	if tok.Provider != prov.Name {
		return GuestTokens{}, false, errRefreshProvider
	}
	m.mintMu.Lock()
	defer m.mintMu.Unlock()
	if cur, ok := m.state.Current(sandbox, service); ok {
		cur.ExpiresAt = tok.ExpiresAt.UTC()
		cur.Scopes = append([]string(nil), tok.Scopes...)
		cur.Account = tok.Account
		return cur, true, nil
	}
	gt, err := m.state.Mint(sandbox, service, tok, prov)
	if err != nil {
		return GuestTokens{}, false, err
	}
	m.log.Info("oauth: made the first placeholders of the sandbox", "sandbox", sandbox, "service", service, "scope", scope)
	return gt, true, nil
}

// Placeholders returns each OAuth placeholder that the sandbox got, of
// all services and generations.
func (m *Manager) Placeholders(sandbox string) []string { return m.state.KnownSandbox(sandbox) }

// SandboxStopped ends the guest logins of the sandbox, and forgets its
// browser grants and its rate count. The sandbox manager calls it when
// the sessions of a running sandbox end.
func (m *Manager) SandboxStopped(sandbox string) {
	m.endGuestLogins(sandbox)
	m.limiter.Forget(sandbox)
	m.grants.Forget(sandbox)
	m.quietMu.Lock()
	delete(m.quiet, sandbox)
	m.quietMu.Unlock()
}

// Forget removes the placeholders of the sandbox, and does all that
// SandboxStopped does. It also cancels the logins on the host for the
// secret scope of the sandbox. A login that saves its record at that time
// removes the record again, and Forget waits for it (see
// forgetHostLogins). The sandbox manager calls Forget when it removes the
// sandbox. The OAuth record of the secret scope of the sandbox stays: the
// removal of the sandbox secrets removes it.
func (m *Manager) Forget(sandbox string) {
	m.SandboxStopped(sandbox)
	if sandbox != secrets.ScopeGlobal {
		m.forgetHostLogins(sandbox)
	}
	if err := m.state.Forget(sandbox); err != nil {
		m.log.Warn("oauth: cannot forget the placeholders of the removed sandbox", "sandbox", sandbox, "error", err)
	}
}

// InjectorHooks returns the OAuth hooks of the credential injector
// (credentials.OAuthHooks).
func (m *Manager) InjectorHooks() InjectorHooks { return InjectorHooks{m: m} }

// InjectorHooks give the credential injector the placeholders and the
// refresh of a Manager. Get them with Manager.InjectorHooks. The methods
// have the names of the credentials.OAuthHooks interface, which a
// sandbox.OAuthHooks method of the Manager would clash with.
type InjectorHooks struct{ m *Manager }

// Placeholders returns each placeholder that the sandbox has for the
// service, of all generations.
func (h InjectorHooks) Placeholders(sandbox, service string) []string {
	return h.m.state.Known(sandbox, service)
}

// Current returns the current placeholders of the sandbox for the
// service.
func (h InjectorHooks) Current(sandbox, service string) (GuestTokens, bool) {
	return h.m.state.Current(sandbox, service)
}

// Lookup tells which token a placeholder of the sandbox and the service
// stands for.
func (h InjectorHooks) Lookup(sandbox, service, placeholder string) (TokenKind, bool) {
	return h.m.state.Lookup(sandbox, service, placeholder)
}

// Fresh returns the record of the scope and the service, refreshed on the
// host when the access token expires within margin (Refresher.Fresh).
func (h InjectorHooks) Fresh(ctx context.Context, scope, service string, margin time.Duration) (Token, error) {
	return h.m.refresher.Fresh(ctx, scope, service, margin)
}
