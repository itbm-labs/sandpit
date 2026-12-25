package sandbox

import (
	"context"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/hostopen"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// open-url@1: the kits can open web pages in the browser of the daemon
// host, with no question for each URL. The user approves the capability
// with the kits.
//
// The guest part uses the BROWSER shim of the OAuth logins. A sandbox whose kits
// select open-url@1 always gets the BROWSER socket (doStart), and the
// guest agent makes the xdg-open helper guestproto.KitOpenURLHelper before
// the install hooks (guest openurl.go). The first policy step of a start
// (Phase) records the open-url state of the sandbox, and sets BROWSER to
// the helper for the workload, for each exec, and for each hook that
// declares BROWSER. GuestReady refuses a guest agent that cannot make the
// helper.
//
// The runtime of such a boot keeps the open-url state (runtime.openURL),
// and its browser loop (browser.go) gives each URL to serveKitOpenURL, not
// to the OAuth hooks. serveKitOpenURL:
//
//  1. refuses the URL when the open-url state ended (the sandbox stopped,
//     or a new start replaced it), or when the organisation policy turns
//     the browser shim off;
//  2. counts the URL in the limiter of the sandbox, also a URL that is not
//     valid, and refuses it when the limiter is empty;
//  3. checks the URL on the host with hostopen.ParseKitURL: an absolute
//     http or https URL with a host, and no user name, password, white
//     space, control character or backslash;
//  4. refuses a host name of the sandbox network (*.sandpit.internal),
//     and a host that an explicit deny rule of the network policy of the
//     sandbox denies. Other hosts need no allow rule: the network policy
//     does not govern the browser of the host;
//  5. with kit_options.open_url_isolated, accepts the URL and opens
//     nothing. Else it opens the URL with hostopen.Opener.OpenKit: the
//     program of oauth.open_command, of BROWSER or of the system, with the
//     URL as one argument and no shell.
//
// The limiter is a token bucket. It holds kitOpenURLBurst URLs, or
// kit_options.open_url_budget URLs when the option is set, and gets one
// more URL every kitOpenURLRefill. The browser loop handles at most
// maxBrowserCalls URLs of a sandbox at the same time, the guest agent
// queues at most 8, and each URL has at most browserCallTimeout.
//
// When the organisation policy turns the browser shim off, or when no
// program of the host can open a web page and the URLs are not isolated,
// the daemon does not claim open-url@1 (kitOpenURLClaim): the kits must
// not need it, and an optional entry is skipped.
//
// No log line, event or error holds a URL. The log lines name the host
// only, because the path, the query and the fragment can hold a login
// code.

func init() { registerKitHandler(kitOpenURLHandler{}) }

const (
	// kitOpenURLBurst is the default number of URLs that a sandbox can
	// open at once.
	kitOpenURLBurst = 5
	// kitOpenURLRefill is the time after which the limiter of a sandbox
	// takes one more URL: 5 URLs in each minute.
	kitOpenURLRefill = 12 * time.Second
	// kitOpenURLEnv is the variable of the helper.
	kitOpenURLEnv = "BROWSER"
)

// The reasons of kitOpenURLClaim. They name no path and no value.
const (
	kitOpenURLOrgOff   = "the organisation policy turns the browser shim off"
	kitOpenURLNoOpener = "no program of the daemon host can open a web page; set oauth.open_command, or use --kit-open-url-isolated"
)

// The answers to the guest. They hold no part of the URL.
const (
	msgKitURLEnded    = "The open-url permission of this sandbox does not apply now."
	msgKitURLOrgOff   = "The organisation policy turns the browser shim off."
	msgKitURLRate     = "The sandbox sent too many URLs. Wait, then try again."
	msgKitURLBad      = "Sandpit did not open the URL: "
	msgKitURLInternal = "The host name of the URL works only in the sandbox."
	msgKitURLPolicy   = "A deny rule of the network policy of the sandbox applies to the host of the URL."
	msgKitURLIsolated = "Sandpit accepted the URL. The sandbox keeps its URLs (open_url_isolated), so no browser opened."
	msgKitURLNoOpener = "No program on the host could open the URL."
)

// kitHostOpen opens a checked kit URL on the host. Tests replace it.
var kitHostOpen = func(ctx context.Context, m *manager, u *url.URL) error {
	return m.kitOpener().OpenKit(ctx, u)
}

// kitHostOpenerAvailable tells if a program of the host can open a kit
// URL. Tests replace it.
var kitHostOpenerAvailable = func(m *manager) bool {
	return m.kitOpener().KitAvailable()
}

// kitOpener returns the opener of the kit URLs: the open command of the
// settings, else BROWSER of the daemon and the program of the system.
func (m *manager) kitOpener() hostopen.Opener {
	return hostopen.Opener{Command: slices.Clone(m.settings().OAuth.OpenCommand), Logger: m.log}
}

// kitOpenURLClaim removes the claim of open-url@1 from sel when the host
// cannot give it to the sandbox with the kit options opts. It adds the
// reason to withheld, by short type.
func (m *manager) kitOpenURLClaim(opts *KitOptions, sel *kits.Selector, withheld map[string]string) {
	if !sel.Claimed[spec.CapabilityOpenURL] {
		return
	}
	reason := ""
	switch {
	case !m.orgConstraints().BrowserShimAllowed():
		reason = kitOpenURLOrgOff
	case (opts == nil || !opts.OpenURLIsolated) && !kitHostOpenerAvailable(m):
		reason = kitOpenURLNoOpener
	}
	if reason != "" {
		delete(sel.Claimed, spec.CapabilityOpenURL)
		withheld[kits.ShortType(spec.CapabilityOpenURL)] = reason
	}
}

// kitURLLimiter is the token bucket of the URLs of one sandbox.
type kitURLLimiter struct {
	mu     sync.Mutex
	burst  float64
	tokens float64
	last   time.Time
	now    func() time.Time
}

// newKitURLLimiter returns a full limiter of burst URLs.
func newKitURLLimiter(burst int, now func() time.Time) *kitURLLimiter {
	if burst <= 0 {
		burst = kitOpenURLBurst
	}
	if now == nil {
		now = time.Now
	}
	return &kitURLLimiter{burst: float64(burst), tokens: float64(burst), last: now(), now: now}
}

// allow takes one URL from the limiter. It returns false when the limiter
// is empty.
func (l *kitURLLimiter) allow() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if d := now.Sub(l.last); d > 0 {
		l.tokens = min(l.burst, l.tokens+float64(d)/float64(kitOpenURLRefill))
	}
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

// kitOpenURL is the open-url@1 state of a sandbox that starts or runs.
type kitOpenURL struct {
	// isolated is kit_options.open_url_isolated.
	isolated bool
	limiter  *kitURLLimiter

	mu sync.Mutex
	// ended tells that the run of the state ended: the sandbox stopped.
	ended bool
}

// newKitOpenURL returns the state of a run with the kit options opts.
func newKitOpenURL(opts KitOptions) *kitOpenURL {
	return &kitOpenURL{isolated: opts.OpenURLIsolated, limiter: newKitURLLimiter(opts.OpenURLBudget, nil)}
}

// end ends the run of the state. The daemon then takes no URL with it.
func (k *kitOpenURL) end() {
	k.mu.Lock()
	k.ended = true
	k.mu.Unlock()
}

// active tells that the run of the state did not end.
func (k *kitOpenURL) active() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return !k.ended
}

// kitOpenURLRuns holds the open-url state of each sandbox that starts or
// runs, by sandbox ID. The runtime of a boot keeps the state of the boot
// (runtime.openURL), so that the browser loop never gives a URL of such a
// boot to the OAuth hooks. A stop ends and forgets the state.
var kitOpenURLRuns = struct {
	mu sync.Mutex
	m  map[string]*kitOpenURL
}{m: map[string]*kitOpenURL{}}

// kitOpenURLFor returns the open-url state of the sandbox with this ID, or
// nil.
func kitOpenURLFor(id string) *kitOpenURL {
	kitOpenURLRuns.mu.Lock()
	defer kitOpenURLRuns.mu.Unlock()
	return kitOpenURLRuns.m[id]
}

// kitOpenURLActive returns the open-url state of the sandbox with this ID
// when its run did not end, else nil.
func kitOpenURLActive(id string) *kitOpenURL {
	if k := kitOpenURLFor(id); k != nil && k.active() {
		return k
	}
	return nil
}

// kitOpenURLGuest tells that the sandbox with this ID gets the BROWSER
// socket and the helper for open-url@1 at this boot.
func kitOpenURLGuest(id string) bool { return kitOpenURLActive(id) != nil }

// setKitOpenURL records the state of a new run, and ends the state before.
func setKitOpenURL(id string, k *kitOpenURL) {
	kitOpenURLRuns.mu.Lock()
	old := kitOpenURLRuns.m[id]
	kitOpenURLRuns.m[id] = k
	kitOpenURLRuns.mu.Unlock()
	if old != nil && old != k {
		old.end()
	}
}

// endKitOpenURL ends and forgets the state of the sandbox with this ID.
// A runtime that keeps the state then refuses each URL.
func endKitOpenURL(id string) {
	kitOpenURLRuns.mu.Lock()
	k := kitOpenURLRuns.m[id]
	delete(kitOpenURLRuns.m, id)
	kitOpenURLRuns.mu.Unlock()
	if k != nil {
		k.end()
	}
}

// kitOpenURLHandler is the handler of open-url@1.
type kitOpenURLHandler struct{}

func (kitOpenURLHandler) Types() []string { return []string{spec.CapabilityOpenURL} }

// Prepare and Recreate change nothing: kitOpenURLClaim judged the host
// when the kits composed.
func (kitOpenURLHandler) Prepare(context.Context, *kitCreate) error { return nil }

func (kitOpenURLHandler) Recreate(context.Context, *kitCreate, *kits.KitState) error { return nil }

// Phase refuses the start when the organisation policy turns the browser
// shim off. The first policy step of a start records the open-url state
// of the sandbox, and puts the open-url setting and BROWSER in the guest
// config before buildSpec copies it.
func (kitOpenURLHandler) Phase(_ context.Context, kr *kitRun, phase string) error {
	if !kr.tr.OpenURL {
		return nil
	}
	if !kr.m.orgConstraints().BrowserShimAllowed() {
		return errOrgLocked("Turn the capability off (sandpit recreate "+kr.sb.Name+" --reject-capability open-url@1), or ask your administrator. Run: sandpit policy org show",
			"the organisation policy turns the browser shim off, so sandbox %s cannot have open-url@1", kr.sb.Name)
	}
	if phase != kitStartPhase(kr) {
		return nil
	}
	setKitOpenURL(kr.sb.ID, newKitOpenURL(kr.opts))
	applyKitOpenURLConfig(kr)
	return nil
}

// applyKitOpenURLConfig puts the open-url setting in the guest config, and
// BROWSER in the environment of the workload, of each exec and of each
// hook that declares it.
func applyKitOpenURLConfig(kr *kitRun) {
	cfg := &kr.tr.Config
	cfg.OpenURL = &guestproto.KitOpenURL{Isolated: kr.opts.OpenURLIsolated, Budget: kr.opts.OpenURLBudget}
	env := map[string]string{kitOpenURLEnv: guestproto.KitOpenURLHelper}
	kitCredHookEnv(cfg.Install, kr.tr.InstallEnv, env)
	kitCredHookEnv(cfg.Startup, kr.tr.StartupEnv, env)
	if cfg.RuntimeEnv == nil {
		cfg.RuntimeEnv = map[string]string{}
	}
	cfg.RuntimeEnv[kitOpenURLEnv] = guestproto.KitOpenURLHelper
}

// GuestReady refuses a guest agent that has no BROWSER socket or cannot
// make the helper.
func (kitOpenURLHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	if !kr.tr.OpenURL || !kitOpenURLGuest(kr.sb.ID) {
		return nil
	}
	if err := kitGuestFeature(ctx, rt, kr.sb, guestproto.FeatureBrowser, "open-url@1"); err != nil {
		return err
	}
	return kitGuestFeature(ctx, rt, kr.sb, guestproto.FeatureKitOpenURL, "open-url@1")
}

func (kitOpenURLHandler) Started(context.Context, *entry) error { return nil }

func (kitOpenURLHandler) Stopped(e *entry) { endKitOpenURL(kitEntryID(e)) }

func (kitOpenURLHandler) Removed(e *entry) { endKitOpenURL(kitEntryID(e)) }

// Recovered takes the URLs of a running sandbox again when a new daemon
// loads it. The guest kept its helper and its socket. The limiter starts
// full. The runtime of the sandbox starts after the handlers
// (kitRecovered), so its browser loop sees the state.
func (kitOpenURLHandler) Recovered(_ context.Context, e *entry) error {
	// kitRecovered sets e.kitRun before it calls the handlers, in the same
	// goroutine.
	kr := e.kitRun
	if kr == nil || !kr.tr.OpenURL {
		return nil
	}
	setKitOpenURL(kr.sb.ID, newKitOpenURL(kr.opts))
	return nil
}

// serveKitOpenURL handles one URL of the sandbox of rt for open-url@1
// with the state k. See the comment at the top of the file for the steps.
// The URL and the process come from the guest.
func (rt *runtime) serveKitOpenURL(ctx context.Context, k *kitOpenURL, req oauth.BrowserRequest) oauth.BrowserResult {
	m := rt.m
	refuse := func(msg string) oauth.BrowserResult { return oauth.BrowserResult{Message: msg} }
	if !k.active() || kitOpenURLFor(rt.id) != k {
		return refuse(msgKitURLEnded)
	}
	if !m.orgConstraints().BrowserShimAllowed() {
		return refuse(msgKitURLOrgOff)
	}
	if !k.limiter.allow() {
		m.log.Info("open-url@1: the sandbox sent too many URLs; refused a URL", "sandbox", rt.name)
		return refuse(msgKitURLRate)
	}
	u, err := hostopen.ParseKitURL(req.URL)
	if err != nil {
		reason := hostopen.KitURLReason(err)
		m.log.Info("open-url@1: refused a URL that is not valid", "sandbox", rt.name, "reason", reason)
		return refuse(msgKitURLBad + reason + ".")
	}
	host := cleanText(u.Host, 260)
	if msg := m.kitOpenURLPolicy(ctx, rt.name, u); msg != "" {
		m.log.Info("open-url@1: refused a URL", "sandbox", rt.name, "host", host, "reason", msg)
		return refuse(msg)
	}
	if k.isolated {
		m.log.Info("open-url@1: accepted a URL; the URLs of the sandbox are isolated, so no browser opened", "sandbox", rt.name, "host", host)
		return oauth.BrowserResult{Opened: true, Message: msgKitURLIsolated}
	}
	if err := kitHostOpen(ctx, m, u); err != nil {
		if ctx.Err() == nil {
			// The errors of OpenKit name programs, never the URL.
			m.log.Warn("open-url@1: no program on the host could open a URL", "sandbox", rt.name, "host", host, "err", cleanText(err.Error(), maxErrText))
		}
		return refuse(msgKitURLNoOpener)
	}
	m.log.Info("open-url@1: opened a URL on the host", "sandbox", rt.name, "host", host)
	return oauth.BrowserResult{Opened: true}
}

// kitOpenURLPolicy returns the answer for a URL that the network policy
// of the sandbox refuses, else "". A host name of the sandbox network is
// refused. An explicit deny rule for the host and the port refuses the
// URL. A host with no rule, or with an allow or ask decision, passes: the
// user approved open-url@1 with the kits. HTTP rules for a path do not
// apply.
func (m *manager) kitOpenURLPolicy(ctx context.Context, sandbox string, u *url.URL) string {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "sandpit.internal" || strings.HasSuffix(host, ".sandpit.internal") {
		return msgKitURLInternal
	}
	if m.pol == nil {
		return ""
	}
	port := 443
	if u.Scheme == "http" {
		port = 80
	}
	if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 && p <= 65535 {
		port = p
	}
	// The decision is for the host and the port only. The path can hold a
	// login code, so it does not go to a decision hook.
	req := policy.Request{Sandbox: sandbox, Port: uint16(port), Phase: policy.PhaseConnection}
	if a, err := netip.ParseAddr(host); err == nil {
		req.IP = a.Unmap()
	} else {
		req.Host = host
	}
	if d := m.pol.Decide(ctx, req); d.Action == policy.Deny && d.Explicit {
		return msgKitURLPolicy
	}
	return ""
}
