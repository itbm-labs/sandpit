package sandbox

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

const (
	// guestDialTimeout limits a connection to the guest agent.
	guestDialTimeout = 10 * time.Second
	// lookupTimeout limits a process lookup for an approval prompt.
	lookupTimeout = 2 * time.Second
	// statusTimeout limits the agent status call and the helper stats call
	// of Get.
	statusTimeout = 2 * time.Second
	// guestLimitedTimeout limits the health call that reads the limited
	// features of the guest after a start.
	guestLimitedTimeout = 30 * time.Second
	// guestLimitedWait limits the time that startRuntime waits for that
	// call. The call continues after it, but the start does not wait.
	guestLimitedWait = 2 * time.Second
	// loadWait limits the time that the load of all sandboxes waits for
	// their guests (waitRuntimes).
	loadWait = time.Second
)

// runtime holds the sessions of a running sandbox: the helper session loop
// with the gateway, the guest agent client, the Git guard, the disk check,
// the published ports (ports.go), the SSH agent forwarding (sshagent.go),
// the replay of host file events (fsevents.go), the list of the listening
// ports (portwatch.go), and the BROWSER shim and the redirect forwards of
// OAuth logins (browser.go).
type runtime struct {
	m    *manager
	e    *entry
	id   string
	name string
	// portConns counts the open connections of DialPort.
	portConns atomic.Int32
	drv       backend.Driver
	gsb       *gateway.Sandbox

	// ctx ends when the sessions stop.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	guard *guardRun

	// opened are the channels that close when the runtime has the limited
	// features of the guest and the listeners of the published ports.
	opened []<-chan struct{}

	gmu sync.Mutex
	gc  *guestproto.Client
	// gfeatures are the features in the hello answer of gc.
	gfeatures []string

	// ready closes when the boot steps of the guest agent ended
	// (ready.go).
	ready chan struct{}

	// fwd forwards the published ports. The end of the sessions closes
	// it.
	fwd *portfwd.Forwarder
	// fdial serialises the dials of the forward session. It has a
	// capacity of one.
	fdial chan struct{}
	// fmu guards fc and fwdErr. fc is the client of the forward session,
	// or nil. fwdErr is not nil when the guest agent cannot forward
	// ports.
	fmu    sync.Mutex
	fc     *guestproto.Client
	fwdErr *Error

	// ssh is the SSH agent forwarding, or nil when the sandbox does not
	// forward the SSH agent.
	ssh *sshRun

	// openURL is the open-url@1 state of the boot (kit_openurl.go), or nil
	// when the kits of the sandbox do not select open-url@1.
	openURL *kitOpenURL

	// rmu guards redirects, the open redirect forwards of the OAuth logins
	// of the guest (browser.go), and rclosed, which is true after the end
	// of the sessions.
	rmu       sync.Mutex
	redirects map[*redirect]struct{}
	rclosed   bool

	// lmu guards listen, the last list of the listening ports of the guest,
	// and autoOff, the guest ports whose auto port the user removed
	// (portwatch.go).
	lmu     sync.Mutex
	listen  []guestproto.ListenPort
	autoOff map[uint16]bool

	// hmu guards hsess, the current helper session, or nil. The helper
	// keeps one session, and a new session replaces the old one, so the
	// helper calls of the daemon go on this session. hmu also guards
	// stats and guestStats, the stats calls to the helper and to the guest
	// that are in progress, or nil.
	hmu        sync.Mutex
	hsess      *helperproto.Session
	stats      *statsCall
	guestStats *guestStatsCall

	// agent is what the agent does now (agentstate.go), or nil. It is
	// guarded by manager.mu.
	agent *agentstate.Status

	sessOnce sync.Once
	stopOnce sync.Once

	// hostEvents tells the reviewLoop of a change of the host workspace
	// (reviewbase.go). hostWatched is true while the fsLoop watches the
	// workspace of a sandbox in review mode.
	hostEvents  chan struct{}
	hostWatched atomic.Bool
	// hostSync keeps the results of the host versions that the daemon sent
	// to the guest agent (reviewsync.go).
	hostSync hostSync

	// started is the time at which the runtime started. output is the
	// number of bytes that the agent session wrote in this runtime, when
	// hasOutput is true (activity.go).
	started   time.Time
	output    atomic.Int64
	hasOutput atomic.Bool

	// run is the start time of the sandbox (Sandbox.StartedAt), and helper
	// tells that the sandbox is an MCP helper, which has no agent. A value
	// in agentStarted tells logLoop to look for the agent session
	// (logs.go).
	run          time.Time
	helper       bool
	agentStarted chan struct{}

	// stopping is true from the start of a stop of the sandbox (doStop).
	// The guest can close its streams before the sessions stop, so the
	// SSH connections read it to report the stop (sshserver.go).
	stopping atomic.Bool
}

// guardRun is a Git guard and the context of its Run.
type guardRun struct {
	g      *workspace.GitGuard
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// newGuardFor makes the Git guard of a sandbox for the Git directories of
// gs, or returns nil when there is nothing to guard. The Git directories
// in fresh are not trusted, and known are the config values that the guard
// trusts (GuardConfig.Known). The guard takes its snapshot now.
func (m *manager) newGuardFor(sb *Sandbox, gs guardSet, known map[string]map[string]workspace.KnownConfig, fresh []string) *guardRun {
	if gs.empty() {
		return nil
	}
	g := workspace.NewGuard(m.guardConfig(sb, gs, known, fresh))
	ctx, cancel := context.WithCancel(m.ctx)
	return &guardRun{g: g, ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

// discard releases a guard that never ran.
func (gr *guardRun) discard() {
	gr.cancel()
	go func() {
		_ = gr.g.Run(gr.ctx)
		close(gr.done)
	}()
}

// startRuntime starts the sessions of a running sandbox (openRuntime), and
// waits up to guestLimitedWait for the limited features of the guest agent
// and for the listeners of the published ports, so that the answer of a
// start has them.
func (m *manager) startRuntime(e *entry, guard *guardRun) {
	m.openRuntime(e, guard)
	m.waitRuntimes(guestLimitedWait, e)
}

// waitRuntimes waits until the runtimes of the sandboxes es have the
// limited features of their guests and the listeners of the published
// ports. It waits for at most wait for all of them.
func (m *manager) waitRuntimes(wait time.Duration, es ...*entry) {
	var opened []<-chan struct{}
	m.mu.Lock()
	for _, e := range es {
		if e.rt != nil {
			opened = append(opened, e.rt.opened...)
		}
	}
	m.mu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	for _, done := range opened {
		select {
		case <-done:
		case <-t.C:
			return
		}
	}
}

// openRuntime starts the sessions of a running sandbox and does not wait
// for the guest. guard can be nil; then the runtime makes a new guard from
// the baseline of the sandbox (reconnectGuard). A runtime whose sessions
// stopped is replaced. It also reads the limited features of the guest
// agent (readGuestLimited) and opens the listeners of the published ports
// (openPorts); runtime.opened tells when these two are done. The replay of
// host file events (fsLoop) starts at the same time.
func (m *manager) openRuntime(e *entry, guard *guardRun) {
	m.dropDeadRuntime(e)
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if guard == nil && !closed {
		m.mu.Lock()
		busy := e.rt != nil
		m.mu.Unlock()
		if !busy {
			sb, _ := m.snapshot(e)
			guard = m.reconnectGuard(sb)
		}
	}
	m.mu.Lock()
	if e.rt != nil || m.closed || e.gone {
		m.mu.Unlock()
		if guard != nil {
			guard.discard()
		}
		return
	}
	sb := cloneSandbox(e.sb)
	drv := m.drivers[sb.Backend]
	if drv == nil {
		m.mu.Unlock()
		if guard != nil {
			guard.discard()
		}
		return
	}
	rt := &runtime{m: m, e: e, id: sb.ID, name: sb.Name, drv: drv, fdial: make(chan struct{}, 1), started: time.Now(),
		run: sb.StartedAt, helper: sb.Helper != nil, agentStarted: make(chan struct{}, 1), hostEvents: make(chan struct{}, 1), ready: make(chan struct{})}
	rt.ctx, rt.cancel = context.WithCancel(m.ctx)
	rt.fwd = rt.newForwarder()
	var creds *credentials.Sandbox
	if sb.Creds != nil {
		creds = cloneSandbox(sb).Creds
	}
	// The MCP gateway serves the sandbox only when it has the gateway at
	// this start: not for a helper, a sandbox made with mcp false, a
	// sandbox with no valid token, or with mcp.gateway off.
	rt.gsb = &gateway.Sandbox{ID: sb.ID, Name: sb.Name, Creds: creds, ProcessLookup: rt.processLookup, NoMirror: !sb.Mirror,
		Agent: sb.Agent, MCPToken: sb.MCPToken, NoMCP: !m.mcpGateway(sb), Traffic: &gateway.Traffic{},
		LocalImages: func() bool {
			// Not after a release with keep: the sandbox is no builder then.
			m.mu.Lock()
			defer m.mu.Unlock()
			return e.sb.Builder != nil && e.sb.Builder.LocalImages
		}}
	rt.ssh = newSSHRun(sb)
	limitedDone, portsDone := make(chan struct{}), make(chan struct{})
	rt.opened = []<-chan struct{}{limitedDone, portsDone}
	e.rt = rt
	n := 8 // helperLoop, logLoop, fsLoop, agentStateLoop, clockLoop, readyLoop, and the two calls at the end
	rt.guard = guard
	if guard != nil {
		n++
	}
	if rt.ssh != nil {
		n++
	}
	// The browser loop serves the OAuth hooks, and open-url@1 of the kits
	// (kit_openurl.go).
	rt.openURL = kitOpenURLActive(sb.ID)
	browser := m.oauth != nil || rt.openURL != nil
	if browser {
		n++
	}
	// A driver with a disk device of the size of the limit applies the
	// disk limit itself: the guest gets ENOSPC, and the sandbox runs on.
	watchDisk := !deviceDiskLimit(drv)
	if watchDisk {
		n++
	}
	_, inReview := reviewMount(sb)
	if inReview {
		n++
	}
	if sb.Helper == nil {
		n++ // useLoop
	}
	// Nobody uses the ports of a helper sandbox of an MCP server, or of a
	// builder sandbox.
	watchPorts := sb.Helper == nil && sb.Builder == nil
	if watchPorts {
		n++
	}
	m.rtWG.Add(n)
	rt.wg.Add(n)
	m.mu.Unlock()

	m.logBook(e).begin()
	rt.goRun(rt.helperLoop)
	rt.goRun(rt.logLoop)
	if watchDisk {
		rt.goRun(rt.diskLoop)
	}
	if sb.Helper == nil {
		rt.goRun(rt.useLoop)
	}
	if guard != nil {
		rt.goRun(func() {
			defer close(guard.done)
			if err := guard.g.Run(guard.ctx); err != nil {
				m.log.Warn("git guard stopped", "sandbox", sb.Name, "err", err)
			}
		})
	}
	if rt.ssh != nil {
		rt.goRun(rt.sshLoop)
	}
	if browser {
		rt.goRun(rt.browserLoop)
	}
	rt.goRun(rt.fsLoop)
	rt.goRun(rt.agentStateLoop)
	if inReview {
		rt.goRun(rt.reviewLoop)
	}
	rt.goRun(rt.clockLoop)
	if watchPorts {
		rt.goRun(rt.portWatchLoop)
	}
	rt.goRun(rt.readyLoop)
	rt.goRun(func() {
		defer close(limitedDone)
		rt.readGuestLimited()
	})
	rt.goRun(func() {
		defer close(portsDone)
		rt.openPorts()
	})
}

// readGuestLimited reads the limited features that the guest agent reports
// in a health answer, and puts them in the limited features of the sandbox
// (guestLimited). sandpit-init makes the checks of these features before
// it listens, so its first answer has them all. When the call fails, the
// sandbox keeps the features of the last answer.
func (rt *runtime) readGuestLimited() {
	m := rt.m
	ctx, cancel := context.WithTimeout(rt.ctx, guestLimitedTimeout)
	defer cancel()
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpHealth})
	if err != nil {
		// The error can have the error text of the guest answer.
		m.log.Debug("cannot read the limited features of the guest", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
		return
	}
	m.mu.Lock()
	current := rt.e.rt == rt && !rt.e.gone
	same := slices.Equal(rt.e.sb.Limited, guestLimited(rt.e.sb.Limited, resp.Limited))
	m.mu.Unlock()
	if !current || same {
		return
	}
	m.update(rt.e, func(s *Sandbox) {
		if rt.e.rt == rt {
			s.Limited = guestLimited(s.Limited, resp.Limited)
		}
	})
	m.log.Info("the limited features of the guest changed", "sandbox", rt.name, "guest_limited", guestLimited(nil, resp.Limited))
}

// dropDeadRuntime stops and removes the runtime of e when its sessions
// stopped while the entry kept it, for example after a forced remove whose
// stop failed. A new runtime can then start.
func (m *manager) dropDeadRuntime(e *entry) {
	m.mu.Lock()
	old, closed := e.rt, m.closed
	m.mu.Unlock()
	if old == nil || old.ctx.Err() == nil || closed {
		return
	}
	old.stop()
	m.mu.Lock()
	if e.rt == old {
		e.rt = nil
		clear(e.execs)
	}
	m.mu.Unlock()
}

// goRun runs f as a goroutine of the runtime. The caller added it to the
// wait groups.
func (rt *runtime) goRun(f func()) {
	go func() {
		defer rt.m.rtWG.Done()
		defer rt.wg.Done()
		f()
	}()
}

// stopSessions ends the helper session loop, the disk check, the guest
// clients, the published ports, the redirect forwards of OAuth logins, the
// SSH agent connections, the BROWSER calls and the replay of host file
// events. It removes the SSH signature grants, and tells the OAuth hooks
// (OAuthStopHook). The Git guard keeps running.
func (rt *runtime) stopSessions() {
	rt.sessOnce.Do(func() {
		rt.cancel()
		if rt.ssh != nil {
			rt.ssh.grants.Clear()
		}
		rt.gmu.Lock()
		if rt.gc != nil {
			rt.gc.Close()
			rt.gc, rt.gfeatures = nil, nil
		}
		rt.gmu.Unlock()
		rt.fmu.Lock()
		if rt.fc != nil {
			rt.fc.Close()
			rt.fc = nil
		}
		rt.fmu.Unlock()
		rt.closePorts()
		rt.closeRedirects()
		rt.oauthStopped()
	})
}

// stop ends all goroutines of the runtime. When the sandbox stops, call it
// after the guest has ended: the Git guard ends with one search and check of
// everything (GitGuard.Run), so it also sees the last change of the guest.
func (rt *runtime) stop() {
	rt.stopOnce.Do(func() {
		rt.stopSessions()
		if rt.guard != nil {
			rt.guard.cancel()
		}
		rt.wg.Wait()
	})
}

// helperLoop keeps a helper session with the gateway while the sandbox
// runs. It connects again with a backoff of 0.2 s to 5 s. When the helper
// is gone, it reports the end of the sandbox.
func (rt *runtime) helperLoop() {
	m := rt.m
	backoff := m.backoffMin
	lost := false // the helper was unreachable at the last look
	for {
		if rt.ctx.Err() != nil {
			return
		}
		served := rt.serveHelper()
		if rt.ctx.Err() != nil {
			return
		}
		if served {
			backoff, lost = m.backoffMin, false
		}
		st, err := rt.drv.Status(rt.ctx, rt.id)
		if rt.ctx.Err() != nil {
			return
		}
		// A helper that ends removes its files shortly before its process
		// ends. If its lock file still names it (DataLock.Clear failed), it
		// looks unreachable then. So an unreachable helper gets a second
		// look after the wait.
		unreachable := err == nil && st.State == backend.StateRunning && st.Unreachable
		if err == nil && st.State != backend.StateRunning || unreachable && lost {
			// runtimeEnded stops an unreachable helper.
			m.goBackground(func() { m.runtimeEnded(rt.e, rt, st) })
			return
		}
		lost = unreachable
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, m.backoffMax)
	}
}

// serveHelper runs one helper session. It tells if a session started.
func (rt *runtime) serveHelper() bool {
	m := rt.m
	dctx, cancel := context.WithTimeout(rt.ctx, guestDialTimeout)
	conn, err := rt.drv.DialHelper(dctx, rt.id)
	cancel()
	if err != nil {
		m.log.Debug("cannot connect to the helper", "sandbox", rt.name, "err", err)
		return false
	}
	stop := context.AfterFunc(rt.ctx, func() { conn.Close() })
	defer stop()
	sess, hello, err := helperproto.Client(conn)
	if err != nil {
		conn.Close()
		m.log.Debug("helper handshake failed", "sandbox", rt.name, "err", err)
		return false
	}
	defer sess.Close()
	if hello.SandboxID != "" && hello.SandboxID != rt.id {
		m.log.Warn("the helper socket belongs to another sandbox", "sandbox", rt.name, "helper_sandbox", cleanText(hello.SandboxID, 64))
		return false
	}
	m.log.Debug("helper session started", "sandbox", rt.name, "helper_pid", hello.HelperPID)
	rt.hmu.Lock()
	rt.hsess = sess
	rt.hmu.Unlock()
	defer func() {
		rt.hmu.Lock()
		if rt.hsess == sess {
			rt.hsess = nil
		}
		rt.hmu.Unlock()
	}()
	if err := m.gw.Serve(rt.ctx, rt.gsb, sess); err != nil && rt.ctx.Err() == nil {
		m.log.Debug("helper session ended", "sandbox", rt.name, "err", err)
	}
	return true
}

// statsCall is one stats call to the helper. done is closed when the call
// ends; resp and ok are then set.
type statsCall struct {
	done chan struct{}
	resp helperproto.ControlResponse
	ok   bool
}

// helperStats asks the helper for its counters (OpStats) on the current
// helper session. It returns false when there is no session, or when the
// call fails or takes more than statusTimeout. The answer comes from the
// helper, so the caller checks the values.
//
// At most one call goes to the helper at a time. A caller that comes while
// a call is in progress waits for the answer of that call. Thus a helper
// that does not answer does not collect a stream and a goroutine for each
// Get.
func (rt *runtime) helperStats(ctx context.Context) (helperproto.ControlResponse, bool) {
	rt.hmu.Lock()
	sess, c := rt.hsess, rt.stats
	if sess == nil {
		rt.hmu.Unlock()
		return helperproto.ControlResponse{}, false
	}
	if c == nil {
		c = &statsCall{done: make(chan struct{})}
		rt.stats = c
		// The control call has its own time limit, so the call can end
		// after the wait of the callers.
		go func() {
			resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
			c.resp, c.ok = resp, err == nil && resp.OK
			rt.hmu.Lock()
			rt.stats = nil
			rt.hmu.Unlock()
			close(c.done)
		}()
	}
	rt.hmu.Unlock()
	t := time.NewTimer(statusTimeout)
	defer t.Stop()
	select {
	case <-c.done:
		return c.resp, c.ok
	case <-t.C:
	case <-ctx.Done():
	case <-rt.ctx.Done():
	}
	return helperproto.ControlResponse{}, false
}

// runtimeEnded marks a sandbox as stopped when its helper is gone and no
// operation stopped it. ended is the status that tells this.
func (m *manager) runtimeEnded(e *entry, rt *runtime, ended backend.Status) {
	if err := lockEntry(m.ctx, e); err != nil {
		return
	}
	defer unlockEntry(e)
	m.mu.Lock()
	if e.rt != rt || e.gone {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()
	sb, _ := m.snapshot(e)
	if st, err := rt.drv.Status(m.ctx, rt.id); err == nil && st.State == backend.StateRunning && !m.stopUnreachable(m.ctx, rt.drv, sb, st) {
		// The helper runs again: restart the sessions.
		rt.stop()
		m.mu.Lock()
		e.rt = nil
		m.mu.Unlock()
		m.startRuntime(e, nil)
		return
	}
	rt.stop()
	m.mu.Lock()
	if e.rt == rt {
		e.rt = nil
	}
	clear(e.execs)
	m.mu.Unlock()
	m.logBook(e).endRun()
	reason, msg := endedBy(sb, ended)
	m.log.Info("sandbox stopped", "sandbox", rt.name, "reason", msg)
	m.update(e, func(s *Sandbox) {
		s.State, s.Error, s.StopReason, s.StartedAt = StateStopped, msg, reason, time.Time{}
	})
	m.alertEnded(sb, reason, msg)
	m.consumeBaseline(rt.id, rt)
	m.endHostFiles(e)
	m.giveBackAtStop(m.ctx, e)
	m.kitStopped(e)
	m.runHooks(hookStop, e)
}

// client returns the guest agent client, and makes a new one when the old
// one is done.
func (rt *runtime) client(ctx context.Context) (*guestproto.Client, error) {
	rt.gmu.Lock()
	defer rt.gmu.Unlock()
	if rt.ctx.Err() != nil {
		return nil, backend.ErrNotRunning
	}
	if rt.gc != nil {
		select {
		case <-rt.gc.Done():
			rt.gc.Close()
			rt.gc, rt.gfeatures = nil, nil
		default:
			return rt.gc, nil
		}
	}
	dctx, cancel := context.WithTimeout(ctx, guestDialTimeout)
	defer cancel()
	conn, err := rt.drv.DialGuest(dctx, rt.id)
	if err != nil {
		return nil, err
	}
	type result struct {
		c     *guestproto.Client
		hello guestproto.Response
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		c, hello, err := guestproto.NewClient(conn)
		ch <- result{c, hello, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		rt.gc, rt.gfeatures = r.c, slices.Clone(r.hello.Features)
		return r.c, nil
	case <-dctx.Done():
		conn.Close()
		if r := <-ch; r.c != nil {
			r.c.Close()
		}
		return nil, dctx.Err()
	}
}

// errGuestChanged tells that the guest agent client changed while
// guestFeatures read its features. The caller tries again later.
var errGuestChanged = errors.New("the guest agent connection changed")

// guestFeatures returns the features in the hello answer of the guest
// agent (guestproto.Response.Features). It makes the guest agent client
// when there is none. When the client changes before guestFeatures reads
// its features, it returns errGuestChanged, and not the empty features of
// no client, which a caller would take as an old guest agent.
func (rt *runtime) guestFeatures(ctx context.Context) ([]string, error) {
	c, err := rt.client(ctx)
	if err != nil {
		return nil, err
	}
	rt.gmu.Lock()
	defer rt.gmu.Unlock()
	if rt.gc != c {
		return nil, errGuestChanged
	}
	return slices.Clone(rt.gfeatures), nil
}

// call sends one guest request. It returns when ctx ends, also when the
// guest does not answer.
func (rt *runtime) call(ctx context.Context, req guestproto.Request) (guestproto.Response, error) {
	c, err := rt.client(ctx)
	if err != nil {
		return guestproto.Response{}, err
	}
	st, resp, err := openStream(ctx, c, req)
	if err != nil {
		return resp, err
	}
	st.Close()
	return resp, nil
}

// stream opens a guest stream for a call that carries more data.
func (rt *runtime) stream(ctx context.Context, req guestproto.Request) (net.Conn, guestproto.Response, error) {
	c, err := rt.client(ctx)
	if err != nil {
		return nil, guestproto.Response{}, err
	}
	return openStream(ctx, c, req)
}

// shutdownGuest asks the guest agent to stop all processes, and waits up
// to timeout and a few seconds more.
func (rt *runtime) shutdownGuest(ctx context.Context, timeout time.Duration) {
	cctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()
	_, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: guestproto.ShutdownTimeoutMS(timeout)})
	if err != nil {
		rt.m.log.Debug("guest shutdown call", "sandbox", rt.name, "err", err)
	}
}

// processLookup asks the guest agent which process owns a TCP source port.
// The answer is untrusted guest data.
func (rt *runtime) processLookup(ctx context.Context, port uint16) *approvals.ProcessInfo {
	if port == 0 {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	resp, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpProcessLookup, SrcPort: port})
	if err != nil || !resp.OK {
		return nil
	}
	pid := resp.PID
	if pid < 0 {
		pid = 0
	}
	return &approvals.ProcessInfo{
		PID:     pid,
		Command: cleanText(resp.Command, 256),
		User:    cleanText(resp.User, 64),
	}
}

// deviceDiskLimit tells if drv applies the disk limit itself
// (backend.DeviceDiskLimit): the read-write disk of the sandbox is a
// device of the size of the limit, and the guest gets ENOSPC when it is
// full. The manager then does not stop the sandbox at the limit: DiskUsage counts the blocks of the disk file on
// the host, and the metadata of the file system can make the count a
// little larger than the limit.
func deviceDiskLimit(drv backend.Driver) bool {
	d, ok := drv.(backend.DeviceDiskLimit)
	return ok && d.DeviceDiskLimit()
}

// nextDiskCheck returns the wait before the next disk check of a running
// sandbox whose disk uses n of limit bytes and grew by rate bytes a second
// since the last check. It is interval, and less near the limit: at most
// half the time that the disk needs to reach the limit at that rate, and at
// most a quarter of interval in the last tenth of the limit. It is never
// less than floor.
func nextDiskCheck(interval, floor time.Duration, limit, n int64, rate float64) time.Duration {
	wait := interval
	if rate > 0 {
		left := float64(limit-n) / rate / 2
		if left < wait.Seconds() {
			wait = time.Duration(left * float64(time.Second))
		}
	}
	if n >= limit-limit/10 {
		wait = min(wait, interval/4)
	}
	return max(wait, floor)
}

// stopForDisk stops a running sandbox whose disk uses more than its limit.
// The sandbox keeps msg as its error, so that inspect shows why it
// stopped.
func (m *manager) stopForDisk(e *entry, rt *runtime, msg string) {
	if err := lockEntry(m.ctx, e); err != nil {
		return
	}
	defer unlockEntry(e)
	m.mu.Lock()
	current := e.rt == rt && !e.gone
	m.mu.Unlock()
	if !current {
		// An operation stopped or removed the sandbox first.
		return
	}
	// The user must make the limit larger before the next start, so the daemon
	// gets the commits of a clone now.
	m.checkAtStopFor(m.ctx, e, diskStopTimeout, cloneDiskStopTimeout, StopReasonDiskLimit, msg, nil)
	if err := m.doStopFor(m.ctx, e, diskStopTimeout, StopReasonDiskLimit, msg); err != nil {
		m.log.Warn("cannot stop a sandbox above its disk limit", "sandbox", rt.name, "err", err)
	}
}

// guestRuntime returns the runtime of a running sandbox. A sandbox whose
// kits start has one too: a hook can need a login on the host, and the user
// can look at a hook that hangs (sandpit exec). The guest agent refuses the
// agent session until the kits are ready.
func (m *manager) guestRuntime(e *entry) (*runtime, *Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.gone {
		return nil, newError(CodeNotFound, "", "sandbox %s was removed", e.sb.Name)
	}
	if e.rt == nil || !guestServes(e.sb) {
		return nil, errNotRunning(e.sb.Name)
	}
	return e.rt, nil
}

// guestServes tells if a sandbox that has a runtime serves its guest: it
// runs, or its kits start. A kit sandbox keeps the state starting until its
// hooks end (kitphase.go), and the hooks can use what the agent can use.
func guestServes(sb *Sandbox) bool {
	return sb.State == StateRunning || sb.State == StateStarting && sb.Kit != nil
}

// guestError maps an error of a guest call.
func guestError(name string, err error) *Error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return asError(err, CodeUnavailable)
	}
	if errors.Is(err, backend.ErrNotRunning) {
		return errNotRunning(name)
	}
	return newError(CodeUnavailable, "Check the sandbox: sandpit inspect "+name,
		"cannot reach the guest agent of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
}

// dropGateway closes all streams of a helper session. The manager uses it
// when it has no gateway, so that the guest gets no network.
type dropGateway struct{}

func (dropGateway) Serve(ctx context.Context, _ *gateway.Sandbox, sess *helperproto.Session) error {
	stop := context.AfterFunc(ctx, func() { sess.Close() })
	defer stop()
	for {
		_, st, err := sess.Accept()
		if err != nil {
			return nil
		}
		st.Close()
	}
}

func (dropGateway) Forget(string) {}
