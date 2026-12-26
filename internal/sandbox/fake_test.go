package sandbox

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/ownership"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// fakeDriver is an in-memory backend.Driver. Start serves a fake helper
// session and a fake guest agent over net.Pipe.
type fakeDriver struct {
	name string

	mu       sync.Mutex
	boxes    map[string]*fakeBox
	check    backend.Check
	startErr error
	// onStart, when it is not nil, runs in each Start.
	onStart    func(id string)
	startDelay time.Duration
	usage      map[string]int64
	prepares   map[string]int
	starts     map[string]int
	stops      []string
	removes    []string
	checks     atomic.Int32
	// specs are the specs of the last Start for each sandbox.
	specs map[string]backend.Spec
	// stopReason is the StopReason of the status of a stopped sandbox.
	stopReason string
	// stopErrs is the number of Stop calls that fail and leave the sandbox
	// running.
	stopErrs int
	// removeErr is the error of Remove, when it is not nil.
	removeErr error
	// stopBlock makes Stop wait until it is closed.
	stopBlock chan struct{}
	// stopDelay makes Stop slow.
	stopDelay time.Duration
	// lastWork is the work of the guest just before its end in a Stop that
	// does not fail.
	lastWork func()
	// stopTimeouts are the timeouts of the Stop calls.
	stopTimeouts []time.Duration
	// giveBacks are the calls of GiveBack, and owned is its answer.
	giveBacks []giveBackCall
	owned     ownership.Report
	// diskDelay makes DiskUsage slow. diskCalls counts the calls.
	diskDelay time.Duration
	diskCalls atomic.Int32
	// helperDials and guestDials count the dials.
	helperDials, guestDials atomic.Int32
	// control answers the control requests of the fake helper, as
	// serveControl does. Nil answers each request with OK.
	control func(id string, req helperproto.ControlRequest) helperproto.ControlResponse
	// newGuest, when it is not nil, makes the guest of each new sandbox.
	newGuest func(id string) *fakeGuest
	// onGuest, when it is not nil, changes the guest of each new sandbox
	// before its first use. Set it before the sandbox exists.
	onGuest func(*fakeGuest)
	// guests are the guests that onGuest recorded, also of removed
	// sandboxes (agentbuild_test.go).
	guests []*fakeGuest
	// boot, when it is not nil, is the boot of the guest of each new
	// sandbox (ready_test.go).
	boot *fakeBoot
}

type fakeBox struct {
	running   bool
	lost      bool // the runtime files are gone
	ending    bool // the next Status finds no files, and the one after it no process
	startedAt time.Time
	guest     *fakeGuest
	sessions  []*helperproto.Session
	nSessions int
	conns     []net.Conn
}

func newFakeDriver() *fakeDriver {
	return &fakeDriver{
		name:     "gvisor",
		boxes:    map[string]*fakeBox{},
		check:    backend.Check{Name: "gvisor", Available: true, Limited: []string{"docker"}},
		usage:    map[string]int64{},
		prepares: map[string]int{},
		starts:   map[string]int{},
		specs:    map[string]backend.Spec{},
	}
}

type giveBackCall struct {
	paths []string
	o     ownership.Options
}

func (d *fakeDriver) GiveBack(_ context.Context, paths []string, o ownership.Options) (ownership.Report, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.giveBacks = append(d.giveBacks, giveBackCall{paths, o})
	return d.owned, nil
}

func (d *fakeDriver) Name() string { return d.name }

func (d *fakeDriver) Check(context.Context) backend.Check {
	d.checks.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.check
}

func (d *fakeDriver) box(id string) *fakeBox {
	b := d.boxes[id]
	if b == nil {
		b = &fakeBox{}
		if d.newGuest != nil {
			b.guest = d.newGuest(id)
		} else {
			b.guest = newFakeGuest()
		}
		if d.onGuest != nil {
			d.onGuest(b.guest)
		}
		if d.boot != nil {
			b.guest.boot = d.boot
		}
		d.boxes[id] = b
	}
	return b
}

func (d *fakeDriver) Prepare(_ context.Context, spec *backend.Spec) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.prepares[spec.ID]++
	for _, s := range spec.Shadows {
		if s.File {
			if err := os.MkdirAll(filepath.Dir(s.HostDir), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(s.HostDir, nil, 0o644); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(s.HostDir, 0o755); err != nil {
			return err
		}
	}
	return os.MkdirAll(spec.DataDir, 0o700)
}

func (d *fakeDriver) Start(ctx context.Context, spec *backend.Spec) error {
	d.mu.Lock()
	delay, err, hook := d.startDelay, d.startErr, d.onStart
	d.mu.Unlock()
	if hook != nil {
		hook(spec.ID)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.box(spec.ID)
	if b.running {
		return fmt.Errorf("sandbox %s already runs", spec.ID)
	}
	// Each start makes new runtime files.
	b.running, b.lost = true, false
	b.startedAt = time.Now()
	b.guest.reset()
	b.guest.mu.Lock()
	b.guest.env = maps.Clone(spec.Guest.Env)
	b.guest.mu.Unlock()
	if spec.Guest.Review != nil {
		// As a backend does before it mounts the review overlay.
		b.guest.upper.prune(spec.ReviewPrune)
	}
	d.starts[spec.ID]++
	d.specs[spec.ID] = *spec
	return nil
}

func (d *fakeDriver) Stop(_ context.Context, id string, timeout time.Duration) error {
	d.mu.Lock()
	block, delay := d.stopBlock, d.stopDelay
	d.mu.Unlock()
	if block != nil {
		<-block
	}
	time.Sleep(delay)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stops = append(d.stops, id)
	d.stopTimeouts = append(d.stopTimeouts, timeout)
	if d.stopErrs > 0 {
		d.stopErrs--
		return errors.New("runsc kill failed")
	}
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil
	}
	if d.lastWork != nil {
		d.lastWork()
	}
	d.crashLocked(b)
	return nil
}

// dropConns closes the helper sessions and the guest connections of a
// sandbox that keeps running.
func (d *fakeDriver) dropConns(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil {
		return
	}
	for _, s := range b.sessions {
		s.Close()
	}
	b.sessions = nil
	for _, c := range b.conns {
		c.Close()
	}
	b.conns = nil
}

// crashFor is crash with a StopReason.
func (d *fakeDriver) crashFor(id, reason string) {
	d.mu.Lock()
	d.stopReason = reason
	d.mu.Unlock()
	d.crash(id)
}

// crash stops a sandbox as if its helper died.
func (d *fakeDriver) crash(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if b := d.boxes[id]; b != nil {
		d.crashLocked(b)
	}
}

func (d *fakeDriver) crashLocked(b *fakeBox) {
	b.running = false
	for _, s := range b.sessions {
		s.Close()
	}
	b.sessions = nil
	for _, c := range b.conns {
		c.Close()
	}
	b.conns = nil
}

func (d *fakeDriver) Remove(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if b := d.boxes[id]; b != nil && b.running {
		return errors.New("still runs")
	}
	if d.removeErr != nil {
		return d.removeErr
	}
	d.removes = append(d.removes, id)
	delete(d.boxes, id)
	return nil
}

func (d *fakeDriver) Status(_ context.Context, id string) (backend.Status, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return backend.Status{State: backend.StateStopped, StopReason: d.stopReason}, nil
	}
	st := backend.Status{State: backend.StateRunning, HelperPID: 4242, StartedAt: b.startedAt, Unreachable: b.lost || b.ending}
	if b.ending {
		b.running = false
	}
	return st, nil
}

func (d *fakeDriver) DialHelper(_ context.Context, id string) (net.Conn, error) {
	d.helperDials.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running || b.lost {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	go func() {
		sess, err := helperproto.Server(c2, helperproto.Hello{SandboxID: id, HelperPID: 4242})
		if err != nil {
			c2.Close()
			return
		}
		d.mu.Lock()
		// A new session replaces the old one, as in the real helper.
		for _, s := range b.sessions {
			s.Close()
		}
		b.sessions = []*helperproto.Session{sess}
		b.nSessions++
		running := b.running
		d.mu.Unlock()
		if !running {
			sess.Close()
			return
		}
		d.serveControl(id, sess)
	}()
	return c1, nil
}

// serveControl answers the control requests of the daemon on a fake helper
// session, as the real helper does, until the session ends.
func (d *fakeDriver) serveControl(id string, sess *helperproto.Session) {
	for {
		hdr, st, err := sess.Accept()
		if err != nil {
			return
		}
		if hdr.Type != helperproto.TypeControl {
			st.Close()
			continue
		}
		go func() {
			defer st.Close()
			var req helperproto.ControlRequest
			if helperproto.ReadJSON(st, &req) != nil {
				return
			}
			d.mu.Lock()
			f := d.control
			d.mu.Unlock()
			resp := helperproto.ControlResponse{OK: true}
			if f != nil {
				resp = f(id, req)
			}
			_ = helperproto.WriteJSON(st, resp)
		}()
	}
}

func (d *fakeDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.guestDials.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running || b.lost {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	g := b.guest
	go func() {
		_ = guestproto.Serve(c2, g)
		c2.Close()
	}()
	return c1, nil
}

func (d *fakeDriver) DiskUsage(ctx context.Context, id string) (int64, error) {
	d.diskCalls.Add(1)
	d.mu.Lock()
	delay := d.diskDelay
	d.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.usage[id], nil
}

func (d *fakeDriver) UnpackLayers(_ context.Context, _ []string, dst string) error {
	return os.MkdirAll(filepath.Join(dst, "etc"), 0o755)
}

func (d *fakeDriver) sessions(id string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if b := d.boxes[id]; b != nil {
		return b.nSessions
	}
	return 0
}

func (d *fakeDriver) guest(id string) *fakeGuest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.box(id).guest
}

func (d *fakeDriver) spec(id string) backend.Spec {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.specs[id]
}

func (d *fakeDriver) setUsage(id string, n int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.usage[id] = n
}

// fakeGuest is a fake sandpit-init.
type fakeGuest struct {
	mu     sync.Mutex
	execs  map[string]*guestproto.Request
	exited map[string]int
	reqs   []guestproto.Request
	put    []string
	// shutdowns counts the shutdown requests since the last start.
	shutdowns int
	// cpu is the CPUNanos of the hello and health answers.
	cpu atomic.Int64
	// limited is the Limited of the hello and health answers.
	limited []string
	// features is the Features of the hello and health answers. An
	// OpPortForward call needs guestproto.FeaturePortForward, as in an old
	// guest agent.
	features []string
	// clockFail is the error of the clock calls (clock_test.go).
	clockFail string
	// stats is the answer of the statistics calls (guest_stats_test.go).
	stats guestproto.Stats
	// conversation is the answer of each OpAgentConversation call.
	// promptConversation is the answer of a call that finds also the
	// conversations of a prompt: its item has no Contains.
	conversation, promptConversation bool
	// forward, when it is not nil, serves the forward stream of an
	// OpPortForward call. Nil echoes the data (echoForward).
	forward func(port uint16, fc *guestproto.ForwardConn)
	// forwardFail, when it is not empty, is the error of each
	// OpPortForward call. forwardHold, when it is not nil, makes each
	// OpPortForward call wait for it to close before the answer.
	forwardFail string
	forwardHold chan struct{}
	// forwards counts the OpPortForward streams that are open.
	forwards atomic.Int32
	// browser serves the OpBrowserAccept calls. The calls need
	// guestproto.FeatureBrowser in features.
	browser *fakeBrowser
	// agentState serves the stream of each OpAgentState call after the
	// answer. The calls need guestproto.FeatureAgentState in features.
	agentState func(st net.Conn)
	// upper is the upper layer of the review overlay. It serves the
	// OpReviewList and OpReviewGet calls, which need
	// guestproto.FeatureReview in features (reviewmode_test.go).
	upper *fakeUpper
	// attach, when it is not nil, serves the stream of each OpExecAttach
	// call after the answer (mcphelper_test.go). Nil writes one output
	// frame and the exit code 3.
	attach func(req guestproto.Request, st net.Conn)
	// agentPID, when it is not 0, is the process ID of the agent session.
	agentPID int
	// kit, when it is not nil, gives the answer of each OpKitInstall and
	// OpKitStart call (kits_test.go). Nil answers OK with no hook result.
	// The calls need guestproto.FeatureKit in features.
	kit func(op string) guestproto.Response
	// reverse, when it is not nil, serves each OpPortReverse call
	// (kit_ports_test.go). The calls need guestproto.FeaturePortReverse in
	// features. Nil refuses the calls.
	reverse func(req guestproto.Request, st net.Conn)
	// files, when it is not nil, holds the files that OpFilesGet and
	// OpFilesPut use, by path (history_test.go). Nil gives a file for each
	// path.
	files map[string]string
	// portWatch, when it is not nil, serves each OpPortWatch call
	// (portwatch_test.go). The calls need guestproto.FeaturePortWatch in
	// features. Nil refuses the calls.
	portWatch func(st net.Conn)
	// busy, when it is not nil, tells if the guest refuses a request
	// because its boot steps still run.
	busy func(req guestproto.Request) bool
	// quiesce, when it is not nil, runs in each OpQuiesce call, and tells if
	// all processes ended. The calls need guestproto.FeatureQuiesce in features.
	quiesce func() bool
	// boot, when it is not nil, are the boot steps of the guest: each
	// request other than hello, health and shutdown waits for its end
	// (ready_test.go).
	boot *fakeBoot
	// env is the environment of the new sessions. OpAgentEnv changes it. The
	// calls need guestproto.FeatureAgentEnv in features. envFail, when it is
	// not empty, is the error of each call.
	env     map[string]string
	envFail string
	// freeze, when it is not nil, serves each OpDiskFreeze call. Nil answers
	// OK, waits for the byte of the daemon and answers OK again. The calls
	// need guestproto.FeatureDiskFreeze in features. frozen tells that a
	// call of the default waits.
	freeze func(st net.Conn)
	frozen atomic.Bool
}

// sessionEnv returns the environment of the new sessions.
func (g *fakeGuest) sessionEnv() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.env)
}

// serveFreeze serves one OpDiskFreeze call.
func (g *fakeGuest) serveFreeze(st net.Conn) {
	g.frozen.Store(true)
	defer g.frozen.Store(false)
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	if _, err := io.ReadFull(st, make([]byte, 1)); err != nil {
		return
	}
	g.frozen.Store(false)
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
}

// fakeBrowser is the BROWSER socket of the fake guest. It serves each
// OpBrowserAccept call as the guest agent does: it answers OK, waits for a
// frame of the test or for the end of the call, writes the frame, and
// reads the result of the daemon.
type fakeBrowser struct {
	// off makes each call answer that the BROWSER shim is off.
	off atomic.Bool
	// frames gets the raw frames that the calls write, one for each URL
	// of the shim.
	frames chan []byte
	// results gets the result of the daemon for each frame, or the error
	// of the read.
	results chan browserAnswer
	// accepts counts the calls, waiting the calls that wait for a frame,
	// and ended the calls that the daemon ended before a frame.
	accepts, waiting, ended atomic.Int32
}

// browserAnswer is the answer of the daemon to one frame.
type browserAnswer struct {
	res guestproto.BrowserResult
	err error
}

// serve handles one OpBrowserAccept call.
func (b *fakeBrowser) serve(st net.Conn) {
	b.accepts.Add(1)
	if b.off.Load() {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "the BROWSER shim is off in this sandbox"})
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	// Data or the end of the data from the daemon before the frame ends
	// the call.
	type firstRead struct {
		buf []byte
		err error
	}
	first := make(chan firstRead, 1)
	go func() {
		buf := make([]byte, 16<<10)
		n, err := st.Read(buf)
		first <- firstRead{buf[:n], err}
	}()
	b.waiting.Add(1)
	var frame []byte
	select {
	case frame = <-b.frames:
		b.waiting.Add(-1)
	case <-first:
		b.waiting.Add(-1)
		b.ended.Add(1)
		return
	}
	if _, err := st.Write(frame); err != nil {
		b.results <- browserAnswer{err: err}
		return
	}
	r := <-first
	var rest io.Reader = st
	if r.err != nil {
		rest = bytes.NewReader(nil)
	}
	res, err := guestproto.ReadBrowserResult(io.MultiReader(bytes.NewReader(r.buf), rest))
	b.results <- browserAnswer{res: res, err: err}
}

// refusedGuestPort is a guest port with no listener in the fake guest.
const refusedGuestPort = 1

func newFakeGuest() *fakeGuest {
	g := &fakeGuest{
		features: []string{guestproto.FeaturePortForward, guestproto.FeatureQuiesce},
		browser:  &fakeBrowser{frames: make(chan []byte, 64), results: make(chan browserAnswer, 64)},
		upper:    newFakeUpper(),
	}
	g.reset()
	return g
}

// setForward sets the features and the forward function of the guest.
func (g *fakeGuest) setForward(features []string, f func(port uint16, fc *guestproto.ForwardConn)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.features = features
	g.forward = f
}

// echoForward sends back the data of the daemon. It reads until io.EOF
// while it writes, then closes its write side, as the guest agent does.
func echoForward(_ uint16, fc *guestproto.ForwardConn) {
	if _, err := io.Copy(fc, fc); err == nil {
		_ = fc.CloseWrite()
	}
}

func (g *fakeGuest) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.execs = map[string]*guestproto.Request{}
	g.exited = map[string]int{}
	g.shutdowns = 0
}

func (g *fakeGuest) ops(op string) []guestproto.Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []guestproto.Request
	for _, r := range g.reqs {
		if r.Op == op {
			out = append(out, r)
		}
	}
	return out
}

func (g *fakeGuest) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	g.mu.Lock()
	g.reqs = append(g.reqs, req)
	busy := g.busy
	boot := g.boot
	g.mu.Unlock()
	if !boot.wait(req, st) {
		return
	}
	ok := guestproto.Response{OK: true}
	fail := func(f string, a ...any) {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: fmt.Sprintf(f, a...)})
	}
	if busy != nil && req.Op != guestproto.OpHello && req.Op != guestproto.OpHealth && req.Op != guestproto.OpShutdown && busy(req) {
		fail("the guest is not ready")
		return
	}
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		g.mu.Lock()
		limited := slices.Clone(g.limited)
		features := slices.Clone(g.features)
		step := g.boot.stepName()
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake", Limited: limited, Features: features, CPUNanos: g.cpu.Load(), Boot: step})
	case guestproto.OpStats:
		g.mu.Lock()
		stats := g.stats
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Stats: &stats})
	case guestproto.OpClock:
		g.mu.Lock()
		supported, failText := slices.Contains(g.features, guestproto.FeatureClock), g.clockFail
		g.mu.Unlock()
		switch {
		case !supported:
			fail("unknown operation %q", req.Op)
		case failText != "":
			fail("%s", failText)
		default:
			_ = guestproto.WriteJSON(st, ok)
		}
	case guestproto.OpPortForward:
		g.mu.Lock()
		supported := slices.Contains(g.features, guestproto.FeaturePortForward)
		fwd, failText, hold := g.forward, g.forwardFail, g.forwardHold
		g.mu.Unlock()
		if hold != nil {
			<-hold
		}
		switch {
		case !supported:
			fail("unknown operation %q", req.Op)
			return
		case failText != "":
			fail("%s", failText)
			return
		case req.GuestPort == refusedGuestPort:
			fail("connect to port %d in the guest: connection refused\x1b[2J", req.GuestPort)
			return
		}
		if err := guestproto.WriteJSON(st, ok); err != nil {
			return
		}
		g.forwards.Add(1)
		defer g.forwards.Add(-1)
		fc := guestproto.NewForwardConn(st)
		defer fc.Close()
		if fwd == nil {
			fwd = echoForward
		}
		fwd(req.GuestPort, fc)
	case guestproto.OpExecStart:
		g.mu.Lock()
		if _, exited := g.exited[req.ExecID]; req.New && g.execs[req.ExecID] != nil && !exited {
			g.mu.Unlock()
			fail("%s", guestproto.ErrAgentRunning)
			return
		}
		r := req
		g.execs[req.ExecID] = &r
		delete(g.exited, req.ExecID)
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true, PID: 100})
	case guestproto.OpAgentConversation:
		g.mu.Lock()
		found := g.conversation || g.promptConversation && len(req.Find) > 0 && req.Find[0].Contains == ""
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Found: found})
	case guestproto.OpExecStatus:
		g.mu.Lock()
		_, found := g.execs[req.ExecID]
		code, exited := g.exited[req.ExecID]
		pid := cmp.Or(g.agentPID, 100)
		g.mu.Unlock()
		switch {
		case !found && req.ExecID == guestproto.AgentExecID:
			_ = guestproto.WriteJSON(st, ok)
		case !found:
			fail("no exec %s", req.ExecID)
		case exited:
			_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, ExitCode: &code, PID: pid})
		default:
			_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true, PID: pid})
		}
	case guestproto.OpExecAttach:
		g.mu.Lock()
		_, found := g.execs[req.ExecID]
		g.mu.Unlock()
		if !found {
			fail("no exec %s", req.ExecID)
			return
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true})
		g.mu.Lock()
		attach := g.attach
		g.mu.Unlock()
		if attach != nil {
			attach(req, st)
			return
		}
		_ = guestproto.WriteTyped(st, guestproto.FrameStdout, []byte("hello from "+req.ExecID))
		// Like sandpit-init, record the exit before the exit frame.
		g.mu.Lock()
		g.exited[req.ExecID] = 3
		g.mu.Unlock()
		b, _ := json.Marshal(guestproto.Exit{ExitCode: 3})
		_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
	case guestproto.OpFilesGet:
		if req.Path == "/missing" {
			fail("%s: no such file or folder", req.Path)
			return
		}
		g.mu.Lock()
		files := maps.Clone(g.files)
		g.mu.Unlock()
		if files != nil {
			g.sendFiles(st, req.Path, files)
			return
		}
		_ = guestproto.WriteJSON(st, ok)
		tw := tar.NewWriter(st)
		body := []byte("data of " + req.Path)
		_ = tw.WriteHeader(&tar.Header{Name: filepath.Base(req.Path), Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(body)
		_ = tw.Close()
	case guestproto.OpFilesPut:
		if req.Path == "/missing" {
			fail("%s: no such file or folder", req.Path)
			return
		}
		if req.Path == "/early" {
			// A guest that reads nothing, and answers when the daemon
			// waits to write.
			_ = guestproto.WriteJSON(st, ok)
			time.Sleep(300 * time.Millisecond)
			_ = guestproto.WriteJSON(st, ok)
			return
		}
		_ = guestproto.WriteJSON(st, ok)
		tr := tar.NewReader(st)
		var names []string
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			names = append(names, h.Name)
			g.mu.Lock()
			if g.files != nil {
				b, _ := io.ReadAll(tr)
				g.files[path.Join(req.Path, h.Name)] = string(b)
			}
			g.mu.Unlock()
		}
		_, _ = io.Copy(io.Discard, st)
		g.mu.Lock()
		g.put = append(g.put, names...)
		g.mu.Unlock()
		if slices.Contains(names, "bad") {
			fail("cannot extract bad\x1b[2J")
			return
		}
		_ = guestproto.WriteJSON(st, ok)
	case guestproto.OpBrowserAccept:
		g.mu.Lock()
		supported := slices.Contains(g.features, guestproto.FeatureBrowser)
		g.mu.Unlock()
		if !supported {
			fail("unknown operation %q", req.Op)
			return
		}
		g.browser.serve(st)
	case guestproto.OpAgentState:
		g.mu.Lock()
		serve := g.agentState
		g.mu.Unlock()
		if serve == nil {
			fail("unknown operation %q", req.Op)
			return
		}
		_ = guestproto.WriteJSON(st, ok)
		serve(st)
	case guestproto.OpReviewList, guestproto.OpReviewGet, guestproto.OpReviewBoot, guestproto.OpReviewSync:
		g.mu.Lock()
		supported := slices.Contains(g.features, guestproto.FeatureReview)
		g.mu.Unlock()
		if !supported {
			fail("unknown operation %q", req.Op)
			return
		}
		g.upper.serve(req, st)
	case guestproto.OpAgentFiles:
		g.mu.Lock()
		supported := slices.Contains(g.features, guestproto.FeatureAgentFiles)
		g.mu.Unlock()
		if !supported {
			fail("unknown operation %q", req.Op)
			return
		}
		if err := guestproto.ValidateAgentFiles(req.Files); err != nil {
			fail("%v", err)
			return
		}
		_ = guestproto.WriteJSON(st, ok)
	case guestproto.OpKitInstall, guestproto.OpKitStart:
		g.mu.Lock()
		supported := slices.Contains(g.features, guestproto.FeatureKit)
		kit := g.kit
		g.mu.Unlock()
		if !supported {
			fail("unknown operation %q", req.Op)
			return
		}
		resp := ok
		if kit != nil {
			resp = kit(req.Op)
		}
		_ = guestproto.WriteJSON(st, resp)
	case guestproto.OpPortReverse:
		g.mu.Lock()
		reverse := g.reverse
		if !slices.Contains(g.features, guestproto.FeaturePortReverse) {
			reverse = nil
		}
		g.mu.Unlock()
		if reverse == nil {
			fail("unknown operation %q", req.Op)
			return
		}
		reverse(req, st)
	case guestproto.OpDiskFreeze:
		g.mu.Lock()
		supported, freeze := slices.Contains(g.features, guestproto.FeatureDiskFreeze), g.freeze
		g.mu.Unlock()
		switch {
		case !supported:
			fail("unknown operation %q", req.Op)
		case freeze != nil:
			freeze(st)
		default:
			g.serveFreeze(st)
		}
	case guestproto.OpPortWatch:
		g.mu.Lock()
		watch := g.portWatch
		if !slices.Contains(g.features, guestproto.FeaturePortWatch) {
			watch = nil
		}
		g.mu.Unlock()
		if watch == nil {
			fail("unknown operation %q", req.Op)
			return
		}
		watch(st)
	case guestproto.OpAgentEnv:
		g.mu.Lock()
		supported, failText := slices.Contains(g.features, guestproto.FeatureAgentEnv), g.envFail
		old := maps.Clone(g.env)
		err := guestproto.CheckAgentEnv(req.Env, req.Unset)
		if supported && failText == "" && err == nil {
			maps.Copy(g.env, req.Env)
			for _, k := range req.Unset {
				delete(g.env, k)
			}
		}
		changed := !maps.Equal(old, g.env)
		g.mu.Unlock()
		switch {
		case !supported:
			fail("unknown operation %q", req.Op)
		case failText != "":
			fail("%s", failText)
		case err != nil:
			fail("%v", err)
		default:
			_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Changed: changed})
		}
	case guestproto.OpProcessLookup:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, PID: 77, Command: "curl\x1b[31m evil", User: "agent"})
	case guestproto.OpQuiesce:
		g.mu.Lock()
		supported, end := slices.Contains(g.features, guestproto.FeatureQuiesce), g.quiesce
		g.mu.Unlock()
		if !supported {
			fail("unknown operation %q", req.Op)
			return
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: end != nil && !end()})
	case guestproto.OpShutdown:
		g.mu.Lock()
		g.shutdowns++
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, ok)
	default:
		fail("unknown operation %q", req.Op)
	}
}

// sendFiles answers OpFilesGet from files, which are guest files by path.
func (g *fakeGuest) sendFiles(st net.Conn, root string, files map[string]string) {
	names := slices.DeleteFunc(slices.Sorted(maps.Keys(files)), func(p string) bool {
		return p != root && !strings.HasPrefix(p, root+"/")
	})
	if len(names) == 0 {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: root + ": no such file or folder"})
		return
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
	tw := tar.NewWriter(st)
	for _, p := range names {
		name := path.Base(root) + strings.TrimPrefix(p, root)
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(files[p])), Typeflag: tar.TypeReg, ModTime: time.Unix(1e9, 0)})
		_, _ = io.WriteString(tw, files[p])
	}
	_ = tw.Close()
}

// fakeGateway records the helper sessions that the manager serves.
type fakeGateway struct {
	mu      sync.Mutex
	serves  map[string]int
	forgets []string
	sbs     map[string]*gateway.Sandbox
}

func newFakeGateway() *fakeGateway {
	return &fakeGateway{serves: map[string]int{}, sbs: map[string]*gateway.Sandbox{}}
}

func (g *fakeGateway) Serve(ctx context.Context, sb *gateway.Sandbox, sess *helperproto.Session) error {
	g.mu.Lock()
	g.serves[sb.ID]++
	g.sbs[sb.ID] = sb
	g.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-sess.Done():
	}
	return nil
}

func (g *fakeGateway) Forget(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.forgets = append(g.forgets, id)
}

func (g *fakeGateway) served(id string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.serves[id]
}

func (g *fakeGateway) sandbox(id string) *gateway.Sandbox {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sbs[id]
}

// testEnv is a manager with fakes.
type testEnv struct {
	t      *testing.T
	m      *Manager
	mi     *manager
	drv    *fakeDriver
	gw     *fakeGateway
	bus    *events.Bus
	pol    *policy.Engine
	sec    secrets.Store
	tpl    *templates.Store
	paths  paths.Paths
	layout string
	// rr, when it is not nil, is the driver of the manager in place of
	// drv: drv with backend.ReviewReader (withReviewReader).
	rr *reviewDriver
	// snap, when it is not nil, is the driver of the manager in place of
	// drv: drv with backend.Snapshotter (withSnapshots).
	snap *snapDriver
	// stateWrite, when it is not nil, is manager.stateWrite of the managers
	// that open makes.
	stateWrite func(file string, data []byte) error

	// useInterval, when it is not 0, is the useInterval of the manager.
	useInterval time.Duration
	// diskFree, when it is not nil, is the diskFree of the manager. The
	// manager then checks the free space of the host all the time.
	diskFree func(string) (int64, error)

	smu      sync.Mutex
	settings config.Settings
}

// testImage makes an OCI image with one small layer.
func testImage(t testing.TB, labels map[string]string, workdir string) v1.Image {
	t.Helper()
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS = "linux"
	cfg.Architecture = goruntime.GOARCH
	cfg.Config.WorkingDir = workdir
	cfg.Config.Env = []string{"PATH=/usr/bin:/bin", "IMAGE_VAR=1"}
	cfg.Config.Labels = labels
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte("hello")
	_ = tw.WriteHeader(&tar.Header{Name: "etc/hello", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(body)
	_ = tw.Close()
	data := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
	if err != nil {
		t.Fatal(err)
	}
	img, err = mutate.AppendLayers(img, l)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// writeTestLayout writes an OCI layout with the images "claude", "shell"
// and "codex", and returns its folder.
func writeTestLayout(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "layout")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]v1.Image{
		"claude": testImage(t, map[string]string{
			templates.LabelAgentName:  "claude",
			templates.LabelAgentEnv:   `{"FROM_LABEL":"label","DISABLE_AUTOUPDATER":"1"}`,
			templates.LabelAgentRules: `["api.anthropic.com:443","statsig.anthropic.com:443"]`,
		}, "/home/agent/project"),
		"shell": testImage(t, map[string]string{templates.LabelAgentName: "shell"}, ""),
		"codex": testImage(t, map[string]string{
			templates.LabelAgentName:     "codex",
			templates.LabelAgentServices: `["openai","aws","github","nosuch"]`,
		}, "/"),
	}
	for _, tag := range []string{"claude", "shell", "codex"} {
		if err := lp.AppendImage(imgs[tag], layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": tag})); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type envOpt func(*testEnv, *Options)

func newTestEnv(t *testing.T, opts ...envOpt) *testEnv {
	t.Helper()
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	root := t.TempDir()
	te := &testEnv{
		t:   t,
		drv: newFakeDriver(),
		gw:  newFakeGateway(),
		bus: events.NewBus(4096),
		sec: secrets.NewMemory(),
		paths: paths.Paths{
			ConfigDir:  filepath.Join(root, "c"),
			DataDir:    filepath.Join(root, "d"),
			StateDir:   filepath.Join(root, "s"),
			RuntimeDir: filepath.Join(root, "r"),
		},
	}
	if err := te.paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	te.layout = writeTestLayout(t)
	s := config.Defaults()
	s.Agents = map[string]config.Agent{
		"claude": {Template: "oci-layout:" + te.layout + ":claude"},
		"shell":  {Template: "oci-layout:" + te.layout + ":shell"},
		"codex":  {Template: "oci-layout:" + te.layout + ":codex"},
		"gemini": {Template: "oci-layout:" + te.layout + ":shell"},
	}
	s.Resources = config.Resources{CPUs: 1, Memory: 512 << 20, Disk: 1 << 30}
	te.settings = s
	var err error
	te.pol, err = policy.NewEngine(policy.Options{Path: te.paths.PolicyFile()})
	if err != nil {
		t.Fatal(err)
	}
	te.tpl, err = templates.Open(te.paths.TemplatesDir(), te.drv)
	if err != nil {
		t.Fatal(err)
	}
	o := te.options()
	for _, f := range opts {
		f(te, &o)
	}
	te.open(o)
	return te
}

func (te *testEnv) options() Options {
	var drv backend.Driver = te.drv
	if te.rr != nil {
		drv = te.rr
	}
	if te.snap != nil {
		drv = te.snap
	}
	return Options{
		Paths:     te.paths,
		Settings:  te.getSettings,
		Drivers:   map[string]backend.Driver{"gvisor": drv},
		Templates: te.tpl,
		Policy:    te.pol,
		Secrets:   te.sec,
		Bus:       te.bus,
		CACertPEM: []byte("-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n"),
		Agents:    agentdef.NewStore(te.paths.AgentsDir()),
	}
}

// open makes a manager with o. The fake gateway replaces the real one.
func (te *testEnv) open(o Options) {
	te.t.Helper()
	m, err := newManagerWith(context.Background(), o, func(mi *manager) {
		mi.gw = te.gw
		mi.diskInterval = 20 * time.Millisecond
		// The free space of the computer of the tests must send no alert.
		mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
		if te.diskFree != nil {
			mi.diskFree, mi.hostDiskEvery = te.diskFree, 5*time.Millisecond
		}
		if te.useInterval > 0 {
			mi.useInterval = te.useInterval
		}
		mi.backoffMin = 10 * time.Millisecond
		mi.backoffMax = 50 * time.Millisecond
		mi.portPace = 10 * time.Millisecond
		mi.startTimeout = 5 * time.Second
		if te.stateWrite != nil {
			mi.stateWrite = te.stateWrite
		}
		mi.gitIdentity = func(context.Context) (string, string) { return "Test User", "test@example.com" }
		mi.timeZone = func() string { return "Asia/Tokyo" }
	})
	if err != nil {
		te.t.Fatal(err)
	}
	te.m, te.mi = m, m.impl
	te.t.Cleanup(func() {
		m.Close()
		// A create that was cancelled can leave a pull that still ends.
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		defer cancel()
		_ = te.tpl.Wait(ctx)
	})
}

// reopen closes the manager and opens a new one on the same folders and
// the same driver.
func (te *testEnv) reopen() {
	te.t.Helper()
	if err := te.m.Close(); err != nil {
		te.t.Fatal(err)
	}
	te.open(te.options())
}

func (te *testEnv) getSettings() config.Settings {
	te.smu.Lock()
	defer te.smu.Unlock()
	return te.settings
}

func (te *testEnv) setSettings(f func(*config.Settings)) {
	te.smu.Lock()
	defer te.smu.Unlock()
	f(&te.settings)
}

// wait waits for an operation to finish.
func (te *testEnv) wait(op *Operation) *Operation {
	te.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		o, err := te.m.Operation(op.ID)
		if err != nil {
			te.t.Fatal(err)
		}
		if o.State == OpSucceeded || o.State == OpFailed {
			return o
		}
		time.Sleep(5 * time.Millisecond)
	}
	te.t.Fatalf("operation %s did not finish", op.ID)
	return nil
}

// mustOp waits for an operation and fails the test when it failed.
func (te *testEnv) mustOp(op *Operation, err error) *Operation {
	te.t.Helper()
	if err != nil {
		te.t.Fatalf("operation: %v", err)
	}
	o := te.wait(op)
	if o.State != OpSucceeded {
		te.t.Fatalf("operation %s %s failed: %+v", o.Kind, o.Target, o.Err)
	}
	return o
}

// create makes a sandbox and waits for it.
func (te *testEnv) create(req CreateRequest) *Sandbox {
	te.t.Helper()
	o := te.mustOp(te.m.Create(context.Background(), req))
	if o.Sandbox == nil {
		te.t.Fatal("the create operation has no sandbox")
	}
	sb, err := te.m.Get(context.Background(), o.Sandbox.ID)
	if err != nil {
		te.t.Fatal(err)
	}
	return sb
}

func (te *testEnv) get(key string) *Sandbox {
	te.t.Helper()
	sb, err := te.m.Get(context.Background(), key)
	if err != nil {
		te.t.Fatal(err)
	}
	return sb
}

// eventually waits until f is true.
func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	waittest.Until(t, what, f)
}

// callTimes records the time of each call of a guest operation.
type callTimes struct {
	mu    sync.Mutex
	times []time.Time
}

func (c *callTimes) add() {
	c.mu.Lock()
	c.times = append(c.times, time.Now())
	c.mu.Unlock()
}

func (c *callTimes) all() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.times)
}

// checkBackoff waits for 4 calls, and checks that the time between two of
// them doubles at least, from first.
func (c *callTimes) checkBackoff(t *testing.T, first time.Duration) {
	t.Helper()
	eventually(t, "4 calls", func() bool { return len(c.all()) >= 4 })
	times := c.all()
	for i, want := 1, first; i < 4; i, want = i+1, 2*want {
		if d := times[i].Sub(times[i-1]); d < want-waittest.ClockStep {
			t.Errorf("call %d came %v after the last one, want %v or more", i+1, d, want)
		}
	}
}

// wantCode checks that err is an *Error with code.
func wantCode(t *testing.T, err error, code string) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T), want *Error with code %s", err, err, code)
	}
	if e.Code != code {
		t.Fatalf("error code %s (%s), want %s", e.Code, e.Message, code)
	}
	return e
}

// realTempDir returns a new folder with no symbolic link in its path. The
// temporary folder of the system can have one, for example on macOS, and
// the manager keeps some paths in their real form.
func realTempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// workspaceDir makes a workspace folder with the base name. Its path has
// no symbolic link.
func workspaceDir(t *testing.T, base string) string {
	t.Helper()
	d := filepath.Join(realTempDir(t), base)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

// forgot tells if the gateway forgot the sandbox id.
func (g *fakeGateway) forgot(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Contains(g.forgets, id)
}

// removed tells if the driver removed the sandbox id.
func (d *fakeDriver) removed(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Contains(d.removes, id)
}

// startCount returns the number of starts of the sandbox id.
func (d *fakeDriver) startCount(id string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.starts[id]
}

// putNames returns the names of the files that the guest received.
func (g *fakeGuest) putNames() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.put)
}
