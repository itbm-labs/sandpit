package sandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// browserHooks are fake OAuth hooks that record the BROWSER requests and
// the stops. With gate set, HandleBrowser waits for gate or for the end of
// its context.
type browserHooks struct {
	*fakeOAuth
	mu      sync.Mutex
	reqs    []oauth.BrowserRequest
	stopped []string
	result  oauth.BrowserResult
	gate    chan struct{}
	// active counts the HandleBrowser calls that run, and peak is the
	// largest value of active.
	active, peak atomic.Int32
	// cancelled counts the calls that ended with the end of the context.
	cancelled atomic.Int32
}

func newBrowserHooks() *browserHooks {
	return &browserHooks{fakeOAuth: newFakeOAuth(), result: oauth.BrowserResult{Opened: true, Message: "opened\u202e"}}
}

func (h *browserHooks) HandleBrowser(ctx context.Context, r oauth.BrowserRequest) oauth.BrowserResult {
	n := h.active.Add(1)
	defer h.active.Add(-1)
	for {
		p := h.peak.Load()
		if n <= p || h.peak.CompareAndSwap(p, n) {
			break
		}
	}
	h.mu.Lock()
	h.reqs = append(h.reqs, r)
	gate, res := h.gate, h.result
	h.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			h.cancelled.Add(1)
			return oauth.BrowserResult{Message: "cancelled"}
		}
	}
	return res
}

func (h *browserHooks) SandboxStopped(sandbox string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = append(h.stopped, sandbox)
}

func (h *browserHooks) requests() []oauth.BrowserRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reqs)
}

func (h *browserHooks) stops() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.stopped)
}

// withBrowserHooks gives the manager the fake hooks.
func withBrowserHooks(h *browserHooks) envOpt {
	return func(_ *testEnv, o *Options) { o.OAuth = h }
}

// startBrowserBox creates and starts a sandbox whose guest lists the
// features. It returns the sandbox and the BROWSER socket of its guest.
func startBrowserBox(te *testEnv, name string, features ...string) (*Sandbox, *fakeBrowser) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(te.t, name)})
	g := te.drv.guest(sb.ID)
	g.setForward(features, nil)
	te.mustOp(te.m.Start(bg, sb.Name))
	return te.get(sb.Name), g.browser
}

// browserFrame returns a BrowserOpen frame as the guest agent writes it.
func browserFrame(t *testing.T, o guestproto.BrowserOpen) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := guestproto.WriteBrowserOpen(&b, o); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// rawFrame returns a frame with the payload and a length header of n
// bytes.
func rawFrame(n uint32, payload []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, n)
	return append(out, payload...)
}

// answer waits for the answer of the daemon to a frame.
func (b *fakeBrowser) answer(t *testing.T) browserAnswer {
	t.Helper()
	select {
	case a := <-b.results:
		return a
	case <-time.After(10 * time.Second):
		t.Fatal("no answer of the daemon")
		return browserAnswer{}
	}
}

var allBrowserFeatures = []string{guestproto.FeaturePortForward, guestproto.FeatureBrowser}

// The loop gives the URL of the shim to the hooks with the cleaned process
// data and the services of the sandbox, and sends the cleaned result to
// the guest.
func TestBrowserLoop(t *testing.T) {
	h := newBrowserHooks()
	te := newTestEnv(t, withBrowserHooks(h))
	sb, fb := startBrowserBox(te, "app", allBrowserFeatures...)
	eventually(t, "an accept call waits", func() bool { return fb.waiting.Load() == 1 })

	fb.frames <- browserFrame(t, guestproto.BrowserOpen{URL: "https://example.com/a?b=c", PID: 1 << 30, Command: "node\u202ecli", User: "dev"})
	a := fb.answer(t)
	if a.err != nil || !a.res.Opened || a.res.Message != "opened" {
		t.Fatalf("answer %+v", a)
	}
	reqs := h.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests %+v", reqs)
	}
	r := reqs[0]
	want := approvals.ProcessInfo{PID: 0, Command: "node cli", User: "dev"}
	if r.Sandbox != sb.Name || r.URL != "https://example.com/a?b=c" || r.Process != want || !slices.Contains(r.Services, "anthropic") {
		t.Errorf("request %+v", r)
	}
	// The next accept call waits for the next URL.
	eventually(t, "a new accept call waits", func() bool { return fb.waiting.Load() == 1 })
	fb.frames <- browserFrame(t, guestproto.BrowserOpen{URL: "https://example.com/2", PID: 12, Command: "gh", User: "dev"})
	if a := fb.answer(t); a.err != nil || !a.res.Opened {
		t.Fatalf("answer %+v", a)
	}
	if reqs := h.requests(); len(reqs) != 2 || reqs[1].Process.PID != 12 {
		t.Errorf("requests %+v", reqs)
	}

	// A long message of the hooks is cut, so that the guest takes it.
	h.mu.Lock()
	h.result = oauth.BrowserResult{Message: strings.Repeat("m", 5000)}
	h.mu.Unlock()
	eventually(t, "a new accept call waits", func() bool { return fb.waiting.Load() == 1 })
	fb.frames <- browserFrame(t, guestproto.BrowserOpen{URL: "https://example.com/3"})
	if a := fb.answer(t); a.err != nil || a.res.Opened || len(a.res.Message) > guestproto.MaxBrowserMessage {
		t.Fatalf("answer %v, message of %d bytes", a.err, len(a.res.Message))
	}
}

// A frame that is not valid closes the stream, and the hooks do not see
// it. The loop then opens a new accept call.
func TestBrowserLoopBadFrames(t *testing.T) {
	h := newBrowserHooks()
	te := newTestEnv(t, withBrowserHooks(h))
	_, fb := startBrowserBox(te, "app", allBrowserFeatures...)

	bad := [][]byte{
		// Larger than the limit of 64 KiB.
		rawFrame(1<<20, []byte("{")),
		rawFrame(1<<31, nil),
		// Not a JSON object.
		rawFrame(4, []byte("null")),
		rawFrame(5, []byte("[1,2]")),
		// A URL with a control character, a negative PID, a long command.
		rawFrame(uint32(len(`{"url":"https://a/\u0007"}`)), []byte(`{"url":"https://a/\u0007"}`)),
		rawFrame(uint32(len(`{"url":"https://a/","pid":-1}`)), []byte(`{"url":"https://a/","pid":-1}`)),
		func() []byte {
			p := []byte(`{"url":"https://a/","command":"` + strings.Repeat("c", guestproto.MaxBrowserCommand+1) + `"}`)
			return rawFrame(uint32(len(p)), p)
		}(),
		// An empty URL.
		rawFrame(2, []byte("{}")),
	}
	// A good frame after each bad one resets the backoff of the loop.
	for i, f := range bad {
		eventually(t, "an accept call waits", func() bool { return fb.waiting.Load() == 1 })
		fb.frames <- f
		if a := fb.answer(t); a.err == nil {
			t.Errorf("frame %d: the daemon answered %+v", i, a.res)
		}
		eventually(t, "an accept call waits", func() bool { return fb.waiting.Load() == 1 })
		fb.frames <- browserFrame(t, guestproto.BrowserOpen{URL: "https://example.com/" + itoa(i)})
		if a := fb.answer(t); a.err != nil || !a.res.Opened {
			t.Errorf("good frame after %d: %+v", i, a)
		}
	}
	reqs := h.requests()
	if len(reqs) != len(bad) {
		t.Fatalf("the hooks got %d requests, want %d (the good frames)", len(reqs), len(bad))
	}
	for i, r := range reqs {
		if r.URL != "https://example.com/"+itoa(i) {
			t.Errorf("request %d: %q", i, r.URL)
		}
	}
}

// A flood of URLs gets at most maxBrowserCalls calls of the hooks at the
// same time. The other URLs wait in the queue of the guest.
func TestBrowserLoopFlood(t *testing.T) {
	h := newBrowserHooks()
	h.gate = make(chan struct{})
	te := newTestEnv(t, withBrowserHooks(h))
	_, fb := startBrowserBox(te, "app", allBrowserFeatures...)
	const n = 6
	for i := range n {
		fb.frames <- browserFrame(t, guestproto.BrowserOpen{URL: "https://example.com/" + itoa(i)})
	}
	eventually(t, "two calls run", func() bool { return h.active.Load() == maxBrowserCalls })
	eventually(t, "no accept call", func() bool { return fb.waiting.Load() == 0 })
	time.Sleep(100 * time.Millisecond)
	if p := h.peak.Load(); p != maxBrowserCalls {
		t.Errorf("peak %d, want %d", p, maxBrowserCalls)
	}
	if w := fb.waiting.Load(); w != 0 {
		t.Errorf("%d accept calls wait while all slots are in use", w)
	}
	if left := len(fb.frames); left != n-maxBrowserCalls {
		t.Errorf("%d frames in the queue, want %d", left, n-maxBrowserCalls)
	}
	close(h.gate)
	for range n {
		if a := fb.answer(t); a.err != nil || !a.res.Opened {
			t.Errorf("answer %+v", a)
		}
	}
	if p := h.peak.Load(); p > maxBrowserCalls {
		t.Errorf("peak %d, want at most %d", p, maxBrowserCalls)
	}
}

// A stop ends the accept call that waits and the URL that the hooks
// handle, and tells the hooks.
func TestBrowserLoopStop(t *testing.T) {
	h := newBrowserHooks()
	te := newTestEnv(t, withBrowserHooks(h))
	sb, fb := startBrowserBox(te, "app", allBrowserFeatures...)
	eventually(t, "an accept call waits", func() bool { return fb.waiting.Load() == 1 })
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	eventually(t, "the call ends", func() bool { return fb.ended.Load() == 1 && fb.waiting.Load() == 0 })
	if got := h.stops(); !slices.Contains(got, sb.Name) {
		t.Errorf("stops %q", got)
	}

	// A stop while the hooks handle a URL.
	h.mu.Lock()
	h.gate = make(chan struct{})
	h.mu.Unlock()
	defer close(h.gate)
	te.mustOp(te.m.Start(bg, sb.Name))
	eventually(t, "an accept call waits", func() bool { return fb.waiting.Load() == 1 })
	fb.frames <- browserFrame(t, guestproto.BrowserOpen{URL: "https://example.com/"})
	eventually(t, "the hooks run", func() bool { return h.active.Load() == 1 })
	done := make(chan struct{})
	go func() {
		defer close(done)
		te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop waits for the hooks")
	}
	if a := fb.answer(t); a.err == nil {
		t.Errorf("the guest got a result after the stop: %+v", a.res)
	}
	if h.cancelled.Load() != 1 {
		t.Error("the context of the hooks did not end")
	}
}

// The loop stops quietly when the shim is off or the guest agent is old,
// and does not run with no hooks.
func TestBrowserLoopOff(t *testing.T) {
	t.Run("shim off", func(t *testing.T) {
		h := newBrowserHooks()
		te := newTestEnv(t, withBrowserHooks(h))
		sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app")})
		g := te.drv.guest(sb.ID)
		g.setForward(allBrowserFeatures, nil)
		g.browser.off.Store(true)
		te.mustOp(te.m.Start(bg, sb.Name))
		eventually(t, "one accept call", func() bool { return g.browser.accepts.Load() == 1 })
		time.Sleep(300 * time.Millisecond)
		if n := g.browser.accepts.Load(); n != 1 {
			t.Errorf("%d accept calls, want 1", n)
		}
	})
	t.Run("old guest", func(t *testing.T) {
		h := newBrowserHooks()
		te := newTestEnv(t, withBrowserHooks(h))
		sb, fb := startBrowserBox(te, "app", guestproto.FeaturePortForward)
		time.Sleep(300 * time.Millisecond)
		if n := fb.accepts.Load(); n != 0 || len(te.drv.guest(sb.ID).ops(guestproto.OpBrowserAccept)) != 0 {
			t.Errorf("%d accept calls to an old guest", n)
		}
	})
	t.Run("no hooks", func(t *testing.T) {
		te := newTestEnv(t)
		_, fb := startBrowserBox(te, "app", allBrowserFeatures...)
		time.Sleep(300 * time.Millisecond)
		if n := fb.accepts.Load(); n != 0 {
			t.Errorf("%d accept calls with no hooks", n)
		}
	})
}

// openRedirectFree opens a redirect forward on a free port. Other programs
// can take a free port, so it tries again on a conflict.
func (te *testEnv) openRedirectFree(key string, v6 bool) (uint16, func()) {
	te.t.Helper()
	var err error
	for range 10 {
		port := freeHostPort(te.t)
		var release func()
		release, err = te.m.OpenRedirect(bg, key, port, v6)
		if err == nil {
			return port, release
		}
		var xerr *Error
		if !errors.As(err, &xerr) || xerr.Code != CodeConflict {
			break
		}
	}
	te.t.Fatalf("open a redirect forward on a free port: %v", err)
	return 0, nil
}

// OpenRedirect forwards a host port to the same guest port, as a
// transient mapping that other mappings cannot take.
func TestOpenRedirect(t *testing.T) {
	h := newBrowserHooks()
	te := newTestEnv(t, withBrowserHooks(h))
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	other := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "other"), Start: true})

	port, release := te.openRedirectFree(sb.Name, false)
	addr := netip.AddrPortFrom(portfwd.DefaultHostIP(), port)
	echoThrough(t, addr, []byte("the redirect of the login"))
	reqs := te.drv.guest(sb.ID).ops(guestproto.OpPortForward)
	if len(reqs) != 1 || reqs[0].GuestPort != port {
		t.Errorf("forward requests %+v", reqs)
	}
	// The registry holds the address, but the sandbox does not publish
	// it.
	if owner, ok := te.m.PortRegistry().Lookup(addr.Addr(), addr.Port()); !ok || owner != sb.Name {
		t.Errorf("registry owner %q %v", owner, ok)
	}
	if ports, _ := te.m.Ports(bg, sb.Name); len(ports) != 0 {
		t.Errorf("ports %+v", ports)
	}

	// Nothing else can take the address.
	_, err := te.m.OpenRedirect(bg, sb.Name, port, false)
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Message, "login") {
		t.Errorf("message %q", xerr.Message)
	}
	_, err = te.m.OpenRedirect(bg, other.Name, port, false)
	wantCode(t, err, CodeConflict)
	_, err = te.m.PublishPort(bg, sb.Name, portfwd.Mapping{HostPort: port, GuestPort: 80})
	wantCode(t, err, CodeConflict)
	_, err = te.m.PublishPort(bg, other.Name, portfwd.Mapping{HostPort: port, GuestPort: 80})
	wantCode(t, err, CodeConflict)

	// The release closes the listener and frees the address.
	release()
	wantRefused(t, addr)
	if _, ok := te.m.PortRegistry().Lookup(addr.Addr(), addr.Port()); ok {
		t.Error("the registry keeps the address after the release")
	}
	release()
	if _, err := te.m.PublishPort(bg, other.Name, portfwd.Mapping{HostPort: port, GuestPort: 80}); err != nil {
		t.Errorf("publish after the release: %v", err)
	}
	_, err = te.m.OpenRedirect(bg, sb.Name, port, false)
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Message, "published port") {
		t.Errorf("message %q", xerr.Message)
	}
}

// OpenRedirect refuses a low port, a sandbox that does not run, an old
// guest agent and a host port that another program has.
func TestOpenRedirectRefuses(t *testing.T) {
	te := newTestEnv(t, withBrowserHooks(newBrowserHooks()))
	for _, p := range []uint16{0, 80, 1023} {
		_, err := te.m.OpenRedirect(bg, "nobody", p, false)
		wantCode(t, err, CodeInvalid)
	}
	_, err := te.m.OpenRedirect(bg, "nobody", 45678, false)
	wantCode(t, err, CodeNotFound)
	stopped := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "stopped")})
	_, err = te.m.OpenRedirect(bg, stopped.Name, 45678, false)
	wantCode(t, err, CodeConflict)

	old, _ := startBrowserBox(te, "old", guestproto.FeatureBrowser)
	_, err = te.m.OpenRedirect(bg, old.Name, 45678, false)
	if xerr := wantCode(t, err, CodeConflict); xerr.Hint != oldGuestHint {
		t.Errorf("hint %q", xerr.Hint)
	}

	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := uint16(ln.Addr().(*net.TCPAddr).Port)
	_, err = te.m.OpenRedirect(bg, sb.Name, busy, false)
	wantCode(t, err, CodeConflict)
	if _, ok := te.m.PortRegistry().Lookup(portfwd.DefaultHostIP(), busy); ok {
		t.Error("the registry keeps the address of a failed forward")
	}
	if n := te.mi.mustRuntime(t, sb.Name).redirectCount(); n != 0 {
		t.Errorf("%d redirects after a failed forward", n)
	}
	if st := te.mi.mustRuntime(t, sb.Name).fwd.Status(); len(st) != 0 {
		t.Errorf("forwarder entries %+v after a failed forward", st)
	}
}

// mustRuntime returns the runtime of a running sandbox.
func (m *manager) mustRuntime(t *testing.T, key string) *runtime {
	t.Helper()
	e, xerr := m.lookup(key)
	if xerr != nil {
		t.Fatal(xerr)
	}
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		t.Fatal(xerr)
	}
	return rt
}

// A redirect forward does not take the place of a published port, and the
// published ports do not take the place of a redirect forward.
func TestOpenRedirectPortLimit(t *testing.T) {
	te := newTestEnv(t, withBrowserHooks(newBrowserHooks()))
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	_, release := te.openRedirectFree(sb.Name, false)
	defer release()
	for range portfwd.MaxMappings {
		te.publishFree(sb.Name, 80)
	}
	_, release2 := te.openRedirectFree(sb.Name, false)
	defer release2()
	if n := te.mi.mustRuntime(t, sb.Name).redirectCount(); n != 2 {
		t.Errorf("%d redirects, want 2", n)
	}
}

// A redirect for "localhost" also listens on [::1] when the host has an
// IPv6 loopback.
func TestOpenRedirectIPv6(t *testing.T) {
	te := newTestEnv(t, withBrowserHooks(newBrowserHooks()))
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	port, release := te.openRedirectFree(sb.Name, true)
	defer release()
	echoThrough(t, netip.AddrPortFrom(portfwd.DefaultHostIP(), port), []byte("v4"))
	v6 := netip.AddrPortFrom(netip.IPv6Loopback(), port)
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		if _, ok := te.m.PortRegistry().Lookup(v6.Addr(), v6.Port()); ok {
			t.Error("the registry holds [::1] on a host with no IPv6 loopback")
		}
		t.Skipf("no IPv6 loopback: %v", err)
	}
	ln.Close()
	echoThrough(t, v6, []byte("v6"))
	if _, ok := te.m.PortRegistry().Lookup(v6.Addr(), v6.Port()); !ok {
		t.Error("the registry does not hold [::1]")
	}
	release()
	wantRefused(t, v6)
}

// The end of the sessions closes the redirect forwards and releases their
// addresses. A forward that opens after the end fails.
func TestOpenRedirectStop(t *testing.T) {
	h := newBrowserHooks()
	te := newTestEnv(t, withBrowserHooks(h))
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	port, release := te.openRedirectFree(sb.Name, false)
	addr := netip.AddrPortFrom(portfwd.DefaultHostIP(), port)
	rt := te.mi.mustRuntime(t, sb.Name)
	if rt.redirectCount() != 1 {
		t.Fatalf("%d redirects", rt.redirectCount())
	}
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	wantRefused(t, addr)
	if _, ok := te.m.PortRegistry().Lookup(addr.Addr(), addr.Port()); ok {
		t.Error("the registry keeps the address after the stop")
	}
	if rt.redirectCount() != 0 {
		t.Errorf("%d redirects after the stop", rt.redirectCount())
	}
	if got := h.stops(); !slices.Contains(got, sb.Name) {
		t.Errorf("stops %q", got)
	}
	// The release after the stop does nothing.
	release()
	if rt.addRedirect(&redirect{rt: rt}) {
		t.Error("a stopped runtime takes a redirect")
	}
}

func FuzzReadBrowserOpen(f *testing.F) {
	add := func(o guestproto.BrowserOpen) {
		var b bytes.Buffer
		if err := guestproto.WriteBrowserOpen(&b, o); err == nil {
			f.Add(b.Bytes())
		}
	}
	add(guestproto.BrowserOpen{URL: "https://claude.com/cai/oauth/authorize?a=b", PID: 42, Command: "claude", User: "dev"})
	add(guestproto.BrowserOpen{URL: "https://a/", PID: 1 << 30, Command: "x\u202ey", User: " "})
	f.Add(rawFrame(1<<20, []byte("{")))
	f.Add(rawFrame(4, []byte("null")))
	f.Add([]byte{0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		u, p, err := readBrowserOpen(bytes.NewReader(data))
		if err != nil {
			if u != "" || p != (approvals.ProcessInfo{}) {
				t.Fatalf("data with an error: %q %+v", u, p)
			}
			return
		}
		if err := guestproto.CheckBrowserURL(u); err != nil {
			t.Fatalf("URL %q: %v", u, err)
		}
		if p.PID < 0 || p.PID > maxGuestPID {
			t.Fatalf("PID %d", p.PID)
		}
		if len(p.Command) > guestproto.MaxBrowserCommand || len(p.User) > guestproto.MaxBrowserUser {
			t.Fatalf("command of %d bytes, user of %d bytes", len(p.Command), len(p.User))
		}
		if cleanText(p.Command, guestproto.MaxBrowserCommand) != p.Command || cleanText(p.User, guestproto.MaxBrowserUser) != p.User {
			t.Fatalf("process text is not clean: %q %q", p.Command, p.User)
		}
	})
}
