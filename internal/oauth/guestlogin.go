package oauth

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// Guest logins.
//
// An agent in a sandbox, for example Claude Code or Codex, can start an
// OAuth login itself. It listens on a loopback port of the guest, and it
// opens the authorize URL of its provider with the BROWSER shim. The
// redirect_uri of that URL names the loopback port. After the user logs
// in, the host browser goes to http://localhost:PORT/... on the host. So
// the daemon must forward that host port to the same port in the guest
// while the login runs.
//
// When HandleBrowser opens a login URL with a loopback redirect, it first
// opens a redirect forward with the Redirector (the sandbox manager): the
// host port goes to the same port in the guest. When the host port is in
// use, HandleBrowser opens no browser, so the browser does not send the
// code to another program of the host. A sandbox has at most
// MaxGuestLogins redirect forwards at a time.
//
// A redirect forward closes:
//
//   - GuestLoginGrace after the gateway saves the login of the guest (the
//     code exchange at the token endpoint). The success page of Codex
//     loads from the same port after the exchange.
//   - GuestLoginTimeout after the URL opened, when no login comes.
//   - When the sandbox stops or the daemon removes it.
//
// When the same login URL port opens again while its forward is open, the
// forward stays, and its time limit starts again.
//
// After the gateway saves a login of the guest, the manager also sends
// the agent files of the sandbox to the guest (Options.AgentFiles).

// Limits of the guest logins.
const (
	// GuestLoginTimeout is the longest time that a redirect forward stays
	// open with no login.
	GuestLoginTimeout = 10 * time.Minute
	// GuestLoginGrace is the time that a redirect forward stays open after
	// the login of the guest.
	GuestLoginGrace = 60 * time.Second
	// MaxGuestLogins is the largest number of redirect forwards of one
	// sandbox at a time.
	MaxGuestLogins = 2
)

// agentFilesTimeout limits the push of the agent files after a login of a
// guest. The push waits while another operation of the sandbox runs, for
// example a start.
const agentFilesTimeout = 2 * time.Minute

// Errors of the redirect forwards. They have fixed texts.
var (
	// ErrTooManyLogins tells that the sandbox already has MaxGuestLogins
	// redirect forwards.
	ErrTooManyLogins = errors.New("the sandbox already has " + strconv.Itoa(MaxGuestLogins) +
		" logins that wait for the provider; finish one, or wait " + strconv.Itoa(int(GuestLoginTimeout/time.Minute)) + " minutes")
	// ErrNoRedirector tells that the daemon cannot forward the redirect of
	// a login.
	ErrNoRedirector = errors.New("the daemon cannot forward the login redirect to the sandbox")
	// errLoginEnded tells that the sandbox stopped while the redirect
	// forward opened.
	errLoginEnded = errors.New("the sandbox stopped while Sandpit opened the login redirect")
)

// guestLogin is the redirect forward of one login URL of a sandbox. The
// fields after ready are guarded by Manager.loginMu.
type guestLogin struct {
	sandbox  string
	port     uint16
	provider string
	// ready is closed when OpenRedirect returned. err is its error.
	ready chan struct{}
	err   error
	// release closes the redirect forward. It is nil until ready.
	release func()
	// timer ends the login. gen changes at each new time limit, so that
	// an old timer does nothing.
	timer *time.Timer
	gen   uint64
	// done is true after the gateway saved the login.
	done bool
}

// isReady tells if OpenRedirect returned.
func (l *guestLogin) isReady() bool {
	select {
	case <-l.ready:
		return true
	default:
		return false
	}
}

// startGuestLogin opens the redirect forward of a login URL of the
// sandbox, or keeps the forward that is open for the same port and starts
// its time limit again. It returns an error, and opens nothing, when the
// sandbox has MaxGuestLogins forwards, or when the Redirector fails, for
// example because the host port is in use.
func (m *Manager) startGuestLogin(ctx context.Context, sandbox string, a AuthorizeRequest) error {
	if m.redirector == nil {
		return ErrNoRedirector
	}
	port := a.RedirectPort
	m.loginMu.Lock()
	byPort := m.logins[sandbox]
	if l := byPort[port]; l != nil {
		m.loginMu.Unlock()
		select {
		case <-l.ready:
		case <-ctx.Done():
			return ctx.Err()
		}
		m.loginMu.Lock()
		defer m.loginMu.Unlock()
		switch {
		case l.err != nil:
			return l.err
		case m.logins[sandbox][port] != l:
			return errLoginEnded
		}
		l.done, l.provider = false, a.Provider
		m.armLocked(l, m.loginTimeout)
		return nil
	}
	if len(byPort) >= MaxGuestLogins {
		m.loginMu.Unlock()
		return ErrTooManyLogins
	}
	l := &guestLogin{sandbox: sandbox, port: port, provider: a.Provider, ready: make(chan struct{})}
	if byPort == nil {
		byPort = make(map[uint16]*guestLogin)
		m.logins[sandbox] = byPort
	}
	byPort[port] = l
	m.loginMu.Unlock()

	release, err := m.redirector.OpenRedirect(ctx, sandbox, port, a.RedirectV6())
	m.loginMu.Lock()
	l.err = err
	close(l.ready)
	if err != nil {
		m.removeLocked(l)
		m.loginMu.Unlock()
		return err
	}
	if m.logins[sandbox][port] != l {
		// The sandbox stopped while the forward opened.
		m.loginMu.Unlock()
		release()
		return errLoginEnded
	}
	l.release = release
	m.armLocked(l, m.loginTimeout)
	m.loginMu.Unlock()
	m.log.Info("oauth: opened the redirect forward of a login in the sandbox", "sandbox", sandbox,
		"provider", a.Provider, "port", int(port), "ipv6", a.RedirectV6())
	return nil
}

// armLocked starts a new time limit d for the login. The caller holds
// m.loginMu.
func (m *Manager) armLocked(l *guestLogin, d time.Duration) {
	l.gen++
	gen := l.gen
	if l.timer != nil {
		l.timer.Stop()
	}
	l.timer = time.AfterFunc(d, func() { m.expireLogin(l, gen) })
}

// removeLocked removes the login from the map. The caller holds
// m.loginMu.
func (m *Manager) removeLocked(l *guestLogin) {
	byPort := m.logins[l.sandbox]
	if byPort[l.port] != l {
		return
	}
	delete(byPort, l.port)
	if len(byPort) == 0 {
		delete(m.logins, l.sandbox)
	}
	l.gen++
	if l.timer != nil {
		l.timer.Stop()
	}
}

// expireLogin closes the redirect forward of the login when its time
// limit gen ends.
func (m *Manager) expireLogin(l *guestLogin, gen uint64) {
	m.loginMu.Lock()
	if l.gen != gen || m.logins[l.sandbox][l.port] != l {
		m.loginMu.Unlock()
		return
	}
	done := l.done
	m.removeLocked(l)
	release := l.release
	m.loginMu.Unlock()
	if release != nil {
		release()
	}
	if done {
		m.log.Info("oauth: closed the redirect forward after the login of the sandbox", "sandbox", l.sandbox, "port", int(l.port))
	} else {
		m.log.Info("oauth: closed the redirect forward of a login in the sandbox that did not end in time", "sandbox", l.sandbox,
			"port", int(l.port), "timeout", m.loginTimeout.String())
	}
}

// endGuestLogins closes all redirect forwards of the sandbox at once.
func (m *Manager) endGuestLogins(sandbox string) {
	m.loginMu.Lock()
	var releases []func()
	for _, l := range m.logins[sandbox] {
		m.removeLocked(l)
		if l.release != nil {
			releases = append(releases, l.release)
		}
	}
	m.loginMu.Unlock()
	for _, release := range releases {
		release()
	}
	if len(releases) > 0 {
		m.log.Info("oauth: closed the redirect forwards of the sandbox", "sandbox", sandbox, "forwards", len(releases))
	}
}

// guestLoginDone is the OnGuestLogin function of the Proxy. The gateway
// saved a login of a guest. The redirect forward of the login closes
// after m.loginGrace. When no forward has the port of the redirect URI of
// the code exchange (for example for a manual redirect), the forwards of
// the same provider in the sandbox close. Then the guest gets the agent
// files of the sandbox.
func (m *Manager) guestLoginDone(gl GuestLogin) {
	m.loginMu.Lock()
	byPort := m.logins[gl.Sandbox]
	var hit []*guestLogin
	if l := byPort[gl.RedirectPort]; gl.RedirectPort != 0 && l != nil {
		hit = append(hit, l)
	} else {
		for _, l := range byPort {
			if l.provider == gl.Provider {
				hit = append(hit, l)
			}
		}
	}
	n := 0
	for _, l := range hit {
		if !l.isReady() || l.err != nil {
			continue
		}
		l.done = true
		m.armLocked(l, m.loginGrace)
		n++
	}
	m.loginMu.Unlock()
	if n > 0 {
		m.log.Info("oauth: the login of the sandbox is complete; the redirect forward closes soon", "sandbox", gl.Sandbox,
			"service", gl.Service, "forwards", n, "grace", m.loginGrace.String())
	}
	if m.agentFiles == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentFilesTimeout)
	defer cancel()
	if err := m.agentFiles(ctx, gl.Sandbox); err != nil {
		// The errors of the sandbox manager hold no token.
		m.log.Warn("oauth: cannot send the agent files to the sandbox after its login", "sandbox", gl.Sandbox,
			"service", gl.Service, "error", cleanText(err.Error(), maxBrowserText))
		return
	}
	m.log.Debug("oauth: sent the agent files to the sandbox after its login", "sandbox", gl.Sandbox, "service", gl.Service)
}

// guestLoginPorts returns the ports of the redirect forwards of the
// sandbox that are open, for tests.
func (m *Manager) guestLoginPorts(sandbox string) map[uint16]bool {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	out := map[uint16]bool{}
	for p, l := range m.logins[sandbox] {
		if l.isReady() && l.err == nil {
			out[p] = l.done
		}
	}
	return out
}
