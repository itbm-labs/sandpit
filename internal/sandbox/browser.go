package sandbox

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// The BROWSER shim and the redirect forwards of OAuth logins.
//
// When the daemon has OAuth hooks, each runtime runs browserLoop. A
// runtime whose kits select open-url@1 also runs it, and its URLs go to
// serveKitOpenURL (kit_openurl.go), not to the OAuth hooks. The loop
// keeps one guestproto.OpBrowserAccept call open on the guest session. The
// guest agent answers OK at once. When a guest program opens a URL with
// the BROWSER shim, the guest agent writes one guestproto.BrowserOpen
// frame. The loop reads the frame with a size limit, cleans the process
// data, and gives the URL to OAuthHooks.HandleBrowser in its own goroutine.
// That goroutine writes the guestproto.BrowserResult frame and closes the
// stream. At most maxBrowserCalls URLs of one sandbox are handled at the
// same time: the loop opens the next accept call only when a slot is free,
// and the guest agent keeps the other URLs in its queue.
//
// The loop stops quietly when the guest agent does not list
// guestproto.FeatureBrowser, or when the sandbox started with the BROWSER
// shim off. A frame that is not valid closes the stream, and the next
// accept call waits for a backoff.
//
// OpenRedirect opens the redirect forward of an OAuth login in a running
// sandbox (oauth.Redirector): the host port goes to the same port in the
// guest, on 127.0.0.1 and, for a redirect to "localhost" or "[::1]", also
// on [::1]. The addresses are transient mappings of the port registry and
// of the Forwarder of the runtime: the daemon does not save them, and they
// do not show in the published ports. The end of the sessions of the
// runtime closes them.

const (
	// maxBrowserCalls is the largest number of URLs of one sandbox that
	// the daemon handles at the same time.
	maxBrowserCalls = 2
	// browserBackoffMin and browserBackoffMax limit the wait before a new
	// accept call after a failed one.
	browserBackoffMin = 200 * time.Millisecond
	browserBackoffMax = 30 * time.Second
	// browserWarnFailures is the number of failed accept calls in a
	// series after which the loop logs a warning.
	browserWarnFailures = 5
	// browserCallTimeout limits the handling of one URL. The shim waits
	// at most 3 minutes for its answer.
	browserCallTimeout = 3 * time.Minute
	// browserWriteTimeout limits the write of the result frame.
	browserWriteTimeout = 10 * time.Second
	// minRedirectPort is the lowest port of a redirect forward.
	minRedirectPort = 1024
)

// errBrowserOff tells that the guest agent takes no URLs of the BROWSER
// shim: it is too old, or the sandbox started with the shim off.
var errBrowserOff = errors.New("the guest agent takes no URLs of the BROWSER shim")

// browserGuestError is an error answer of the guest agent to an accept
// call. msg is cleaned.
type browserGuestError struct{ msg string }

func (e *browserGuestError) Error() string {
	return "the guest agent refuses the BROWSER call: " + e.msg
}

// OAuthStopHook is an optional interface of the OAuth hooks. When the
// sessions of a running sandbox end, the manager calls SandboxStopped, so
// that the hooks can end the logins of the sandbox and forget its browser
// grants. The oauth.Manager of the daemon implements it.
type OAuthStopHook interface {
	SandboxStopped(sandbox string)
}

// OpenRedirect opens the redirect forward of an OAuth login in a running
// sandbox: the host port goes to the same port in the guest, on 127.0.0.1
// and, when v6 is true, also on [::1]. A host with no IPv6 loopback gets
// the forward on 127.0.0.1 only. sandbox is an ID or a name. The release
// function closes the forward; a second call does nothing. The end of the
// sessions of the sandbox also closes it. *Manager implements
// oauth.Redirector with this method.
//
// The error codes: CodeInvalid for a port below 1024; CodeConflict when
// another program, a published port or another login has the host
// address, or when the guest agent cannot forward ports; CodeNotFound and
// CodeConflict when the sandbox does not run.
func (m *Manager) OpenRedirect(ctx context.Context, sandbox string, port uint16, v6 bool) (func(), error) {
	return m.impl.openRedirect(ctx, sandbox, port, v6)
}

// Check at build time that the manager is a redirector of package oauth.
var _ oauth.Redirector = (*Manager)(nil)

// redirect is the redirect forward of one login: one or two transient
// mappings of the runtime.
type redirect struct {
	rt       *runtime
	maps     []portfwd.Mapping
	releases []func()
	once     sync.Once
}

// add records a mapping whose host address the registry holds for the
// redirect.
func (rd *redirect) add(mp portfwd.Mapping, release func()) {
	rd.maps = append(rd.maps, mp)
	rd.releases = append(rd.releases, release)
}

// drop closes and releases the last mapping, for example a [::1] address
// that the host does not have.
func (rd *redirect) drop() {
	n := len(rd.maps) - 1
	rd.rt.fwd.Close(rd.maps[n].HostIP, rd.maps[n].HostPort)
	rd.releases[n]()
	rd.maps, rd.releases = rd.maps[:n], rd.releases[:n]
}

// close closes the listeners and their connections, and releases the host
// addresses. A second call does nothing. It takes no lock of the entry, so
// the end of the sessions can call it.
func (rd *redirect) close() {
	rd.once.Do(func() {
		rd.rt.removeRedirect(rd)
		for i, mp := range rd.maps {
			rd.rt.fwd.Close(mp.HostIP, mp.HostPort)
			rd.releases[i]()
		}
	})
}

// openRedirect implements Manager.OpenRedirect.
func (m *manager) openRedirect(ctx context.Context, key string, port uint16, v6 bool) (func(), error) {
	if port < minRedirectPort {
		return nil, errInvalid("Give the login a redirect port from 1024 to 65535.",
			"the redirect port %d is not in the range 1024 to 65535", port)
	}
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return nil, xerr
	}
	// The forward session tells if the guest agent can forward ports.
	rt.probeForward(ctx, guestDialTimeout)
	if xerr := rt.forwardErr(); xerr != nil {
		return nil, xerr
	}
	hosts := []portfwd.Mapping{{HostIP: portfwd.DefaultHostIP(), HostPort: port, GuestPort: port}}
	if v6 {
		hosts = append(hosts, portfwd.Mapping{HostIP: netip.IPv6Loopback(), HostPort: port, GuestPort: port})
	}
	// The program of the login listens on the port already, so the daemon
	// can have published it itself (portwatch.go).
	if err := m.removeAutoPort(e, hosts[0]); err != nil {
		return nil, err
	}
	owner := portfwd.Owner{ID: rt.id, Name: rt.name}
	rd := &redirect{rt: rt}
	for _, mp := range hosts {
		release, err := m.portReg.ReserveTransient(owner, mp)
		if err != nil {
			rd.close()
			return nil, portError(err)
		}
		rd.add(mp, release)
		err = rt.fwd.OpenTransient(ctx, mp)
		switch {
		case err == nil:
		case mp.HostIP.Is6() && errors.Is(err, portfwd.ErrInvalid):
			// The host has no IPv6 loopback. A browser then uses
			// 127.0.0.1 for "localhost".
			rd.drop()
			m.log.Debug("the host has no IPv6 loopback; the login redirect uses 127.0.0.1 only", "sandbox", rt.name, "port", int(port))
		case errors.Is(err, portfwd.ErrClosed):
			rd.close()
			return nil, errNotRunning(rt.name)
		default:
			rd.close()
			return nil, portError(err)
		}
	}
	if !rt.addRedirect(rd) {
		rd.close()
		return nil, errNotRunning(rt.name)
	}
	m.log.Debug("opened the redirect forward of a login", "sandbox", rt.name, "port", int(port), "addresses", len(rd.maps))
	return rd.close, nil
}

// addRedirect records an open redirect forward. It returns false when the
// sessions of the runtime stopped.
func (rt *runtime) addRedirect(rd *redirect) bool {
	rt.rmu.Lock()
	defer rt.rmu.Unlock()
	if rt.rclosed {
		return false
	}
	if rt.redirects == nil {
		rt.redirects = make(map[*redirect]struct{})
	}
	rt.redirects[rd] = struct{}{}
	return true
}

// removeRedirect forgets a redirect forward.
func (rt *runtime) removeRedirect(rd *redirect) {
	rt.rmu.Lock()
	defer rt.rmu.Unlock()
	delete(rt.redirects, rd)
}

// closeRedirects closes all redirect forwards of the runtime. After it,
// the runtime opens no new one. The end of the sessions calls it.
func (rt *runtime) closeRedirects() {
	rt.rmu.Lock()
	rt.rclosed = true
	rds := make([]*redirect, 0, len(rt.redirects))
	for rd := range rt.redirects {
		rds = append(rds, rd)
	}
	rt.rmu.Unlock()
	for _, rd := range rds {
		rd.close()
	}
}

// redirectCount returns the number of open redirect forwards, for tests.
func (rt *runtime) redirectCount() int {
	rt.rmu.Lock()
	defer rt.rmu.Unlock()
	return len(rt.redirects)
}

// oauthStopped tells the OAuth hooks that the sessions of the sandbox
// ended.
func (rt *runtime) oauthStopped() {
	if h, ok := rt.m.oauth.(OAuthStopHook); ok {
		h.SandboxStopped(rt.name)
	}
}

// browserLoop keeps one accept call open while the sandbox runs, and
// handles each URL in its own goroutine. It handles at most
// maxBrowserCalls URLs at the same time. It stops when the sessions stop,
// or when the guest agent takes no URLs of the BROWSER shim.
func (rt *runtime) browserLoop() {
	m := rt.m
	slots := make(chan struct{}, maxBrowserCalls)
	backoff := browserBackoffMin
	failures := 0
	for {
		// With all slots in use, no accept call is open. The guest agent
		// keeps new URLs in its queue.
		select {
		case slots <- struct{}{}:
		case <-rt.ctx.Done():
			return
		}
		st, req, err := rt.browserAccept()
		if err != nil {
			<-slots
			if rt.ctx.Err() != nil {
				return
			}
			if errors.Is(err, errBrowserOff) {
				m.log.Debug("the sandbox has no BROWSER shim; the daemon takes no URLs from it", "sandbox", rt.name,
					"reason", cleanText(err.Error(), maxErrText))
				return
			}
			// The guest agent can answer before it listens on the
			// socket of the shim, so a short series of failures is
			// normal at a start. A frame that is not valid also counts.
			failures++
			if failures == browserWarnFailures {
				m.log.Warn("the BROWSER calls of the guest agent fail", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
			} else {
				m.log.Debug("BROWSER accept call failed", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
			}
			select {
			case <-rt.ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, browserBackoffMax)
			continue
		}
		backoff, failures = browserBackoffMin, 0
		// browserLoop runs as a goroutine of the runtime, so the counters
		// are not zero here.
		m.rtWG.Add(1)
		rt.wg.Add(1)
		go func() {
			defer m.rtWG.Done()
			defer rt.wg.Done()
			defer func() { <-slots }()
			rt.serveBrowser(st, req)
		}()
	}
}

// browserAccept makes one accept call, and waits until a guest program
// opens a URL. It returns the stream and the request for the hooks. It
// returns errBrowserOff when the guest agent does not list
// guestproto.FeatureBrowser, does not know the call, or has the shim off.
func (rt *runtime) browserAccept() (net.Conn, oauth.BrowserRequest, error) {
	features, err := rt.guestFeatures(rt.ctx)
	if err != nil {
		return nil, oauth.BrowserRequest{}, err
	}
	if !slices.Contains(features, guestproto.FeatureBrowser) {
		return nil, oauth.BrowserRequest{}, errBrowserOff
	}
	st, resp, err := rt.stream(rt.ctx, guestproto.Request{Op: guestproto.OpBrowserAccept})
	if err != nil {
		switch {
		case oldGuestText(err.Error()):
			return nil, oauth.BrowserRequest{}, errBrowserOff
		case strings.Contains(resp.Error, "BROWSER shim is off"):
			return nil, oauth.BrowserRequest{}, errBrowserOff
		case resp.Error != "":
			return nil, oauth.BrowserRequest{}, &browserGuestError{msg: cleanText(resp.Error, maxErrText)}
		}
		return nil, oauth.BrowserRequest{}, err
	}
	// Write nothing before the frame. A close ends the call that waits.
	stop := context.AfterFunc(rt.ctx, func() { _ = st.Close() })
	u, proc, err := readBrowserOpen(st)
	if !stop() {
		_ = st.Close()
		return nil, oauth.BrowserRequest{}, backend.ErrNotRunning
	}
	if err != nil {
		_ = st.Close()
		return nil, oauth.BrowserRequest{}, err
	}
	return st, oauth.BrowserRequest{Sandbox: rt.name, Services: rt.loginServices(), URL: u, Process: proc}, nil
}

// readBrowserOpen reads the guestproto.BrowserOpen frame of an accept
// stream. The frame is untrusted guest data: guestproto.ReadBrowserOpen
// limits its size and checks the URL. The process text is cleaned and
// cut, and a PID that is not possible is dropped. The errors do not quote
// the data of the guest.
func readBrowserOpen(r io.Reader) (string, approvals.ProcessInfo, error) {
	o, err := guestproto.ReadBrowserOpen(r)
	if err != nil {
		return "", approvals.ProcessInfo{}, err
	}
	p := approvals.ProcessInfo{
		PID:     o.PID,
		Command: cleanText(o.Command, guestproto.MaxBrowserCommand-3),
		User:    cleanText(o.User, guestproto.MaxBrowserUser-3),
	}
	if p.PID < 0 || p.PID > maxGuestPID {
		p.PID = 0
	}
	return o.URL, p, nil
}

// loginServices returns the credential services that the sandbox binds,
// with no custom secret and no service that takes only an API key. A URL is
// a login URL only for a provider of one of them.
func (rt *runtime) loginServices() []string {
	if rt.gsb == nil || rt.gsb.CurrentCreds() == nil {
		return nil
	}
	var out []string
	for _, b := range rt.gsb.CurrentCreds().Bindings {
		if !b.Custom && !b.KeyOnly && !slices.Contains(out, b.Service) {
			out = append(out, b.Service)
		}
	}
	return out
}

// serveBrowser gives one URL to the OAuth hooks, and writes the result to
// the guest. It closes the stream at the end. The end of the sessions ends
// it.
func (rt *runtime) serveBrowser(st net.Conn, req oauth.BrowserRequest) {
	m := rt.m
	defer st.Close()
	ctx, cancel := context.WithTimeout(rt.ctx, browserCallTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = st.Close() })
	defer stop()
	var res oauth.BrowserResult
	switch {
	case rt.openURL != nil:
		// A sandbox whose kits select open-url@1 (kit_openurl.go).
		res = rt.serveKitOpenURL(ctx, rt.openURL, req)
	case m.oauth != nil:
		res = m.oauth.HandleBrowser(ctx, req)
	default:
		res = oauth.BrowserResult{Message: msgKitURLEnded}
	}
	if ctx.Err() != nil {
		return
	}
	out := guestproto.BrowserResult{Opened: res.Opened, Message: cleanText(res.Message, guestproto.MaxBrowserMessage-3)}
	_ = st.SetWriteDeadline(time.Now().Add(browserWriteTimeout))
	if err := guestproto.WriteBrowserResult(st, out); err != nil && ctx.Err() == nil {
		m.log.Debug("cannot send the BROWSER result to the guest", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
	}
}
