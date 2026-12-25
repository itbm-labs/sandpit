package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
)

// The display of a sandbox.
//
// The guest agent runs the VNC server of the display (guestproto.Config
// .Display). It listens only on a loopback address in the guest. An API
// client, for example client.DialDisplay of the Go SDK, asks the daemon
// for a connection (DialDisplay). The daemon then opens one
// guestproto.OpDisplayConnect stream on the forward session of the
// runtime, and gives the stream to the client. The stream carries the raw
// RFB bytes in both directions. The daemon does not read them.
//
// A running sandbox has at most display.MaxViewers open connections. Each
// connection sends a display.connected event when it opens and a
// display.disconnected event when it closes (events.DisplayEvent, with the
// byte counts and no content), and an info line in the daemon log. The end
// of the runtime (a stop, a guest exit, a remove, Manager.Close) closes
// the connections.

const (
	// displayErrText limits the length of an error text in a display
	// event.
	displayErrText = 256
	// displayStatusTimeout limits a display status call to the guest.
	displayStatusTimeout = 5 * time.Second
	// displayOldGuestHint is the hint for a guest agent with no display.
	displayOldGuestHint = "Stop and start the sandbox to update its guest agent."
)

// DisplayStatus is the display of a sandbox and the state of its VNC
// server. Server and Error come from the guest: they went through
// cleanText.
type DisplayStatus struct {
	// Sandbox is the name of the sandbox.
	Sandbox string `json:"sandbox"`
	// Size is the screen size. The zero value means that the sandbox has
	// no display.
	Size display.Size `json:"size"`
	// State is guestproto.DisplayOff, DisplayStarting, DisplayReady or
	// DisplayFailed. A sandbox that does not run, or that has no display,
	// has DisplayOff.
	State string `json:"state"`
	// Viewers is the number of open viewer connections.
	Viewers int `json:"viewers"`
	// Server names the programs of the display, for example "Xvnc".
	Server string `json:"server,omitempty"`
	// Restarts counts the restarts of the server since the start of the
	// sandbox.
	Restarts int `json:"restarts,omitempty"`
	// Error tells why the server is not ready.
	Error string `json:"error,omitempty"`
}

// Enabled tells if the sandbox has a display.
func (s DisplayStatus) Enabled() bool { return !s.Size.IsZero() }

// DisplayStatus returns the display of a sandbox. For a running sandbox
// with a display, it asks the guest agent for the state of the VNC server.
// A guest agent that does not answer gives the state DisplayFailed, not an
// error.
func (m *Manager) DisplayStatus(ctx context.Context, key string) (DisplayStatus, error) {
	st, xerr := m.impl.displayStatus(ctx, key)
	if xerr != nil {
		return DisplayStatus{}, xerr
	}
	return st, nil
}

// DialDisplay opens a connection to the VNC server of a running sandbox
// with a display. The connection carries the raw bytes of one RFB
// connection. The caller closes it. client names the API client in the
// events and the log line, for example "token ci". The end of ctx stops
// the dial; it does not close a connection that DialDisplay returned.
//
// A sandbox with no display gives CodeConflict with ReasonDisplayOff. A
// sandbox that does not run gives CodeConflict. A sandbox with
// display.MaxViewers open connections gives CodeTooManyRequests. An
// organisation policy that refuses the display gives CodeForbidden with
// ReasonOrgLocked. A guest agent with no display, and a VNC server that is
// not ready, give CodeUnavailable.
func (m *Manager) DialDisplay(ctx context.Context, key, client string) (net.Conn, error) {
	c, xerr := m.impl.dialDisplay(ctx, key, client)
	if xerr != nil {
		return nil, xerr
	}
	return c, nil
}

// checkDisplayRequest checks the display of a create request. The zero
// size means no display.
func checkDisplayRequest(s display.Size) (display.Size, *Error) {
	if s.IsZero() {
		return display.Size{}, nil
	}
	if err := s.Validate(); err != nil {
		return display.Size{}, errInvalid(fmt.Sprintf("Give a size from %dx%d to %dx%d, for example %s.",
			display.MinWidth, display.MinHeight, display.MaxWidth, display.MaxHeight, display.Default()),
			"the display size is not valid: %s", cleanText(err.Error(), maxErrText))
	}
	return s, nil
}

// checkOrgDisplay checks a display against the organisation policy.
func checkOrgDisplay(oc *orgpolicy.Constraints, on bool) *Error {
	if !on || oc.DisplayAllowed() {
		return nil
	}
	if oc.FailClosed() {
		return errOrgInvalid(oc)
	}
	return errOrgLocked("Make the sandbox without a display, or ask your administrator. Run: sandpit policy org show",
		"the organisation policy does not allow a display")
}

// checkReuseDisplay checks the display of a request that finds a sandbox
// that exists. The display is fixed at create.
func checkReuseDisplay(sb *Sandbox, want display.Size) *Error {
	if want.IsZero() || want == sb.Display {
		return nil
	}
	return newError(CodeConflict,
		"The display is fixed at create. Remove the sandbox (sandpit rm "+sb.Name+") and make it again, or give another name.",
		"sandbox %s exists with another display (%s)", sb.Name, sb.Display)
}

// errDisplayOff is the error for a sandbox with no display.
func errDisplayOff(name string) *Error {
	return &Error{
		Code:    CodeConflict,
		Reason:  ReasonDisplayOff,
		Message: fmt.Sprintf("sandbox %s has no display", name),
		Hint:    "The display is fixed at create. Make a new sandbox with a display: sandpit run --display",
	}
}

// displayConfig returns the display of the guest config of a start, or nil
// for a sandbox with no display.
func displayConfig(sb *Sandbox) *guestproto.DisplayConfig {
	if sb.Display.IsZero() {
		return nil
	}
	return &guestproto.DisplayConfig{Width: sb.Display.Width, Height: sb.Display.Height}
}

// displayStatus implements Manager.DisplayStatus.
func (m *manager) displayStatus(ctx context.Context, key string) (DisplayStatus, *Error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return DisplayStatus{}, xerr
	}
	sb, _ := m.snapshot(e)
	st := DisplayStatus{Sandbox: sb.Name, Size: sb.Display, State: guestproto.DisplayOff}
	if sb.Display.IsZero() || sb.State != StateRunning {
		return st, nil
	}
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		// The sandbox stopped after the snapshot.
		return st, nil
	}
	st.Viewers = rt.displayViewers()
	cctx, cancel := context.WithTimeout(ctx, displayStatusTimeout)
	defer cancel()
	gs, err := rt.guestDisplayStatus(cctx)
	switch {
	case err == nil:
	case errors.Is(err, errNoDisplayServer):
		st.State, st.Error = guestproto.DisplayFailed, "the guest agent has no display. "+displayOldGuestHint
		return st, nil
	case errors.Is(err, backend.ErrNotRunning):
		return st, nil
	case ctx.Err() != nil:
		return DisplayStatus{}, asError(ctx.Err(), CodeUnavailable)
	default:
		st.State, st.Error = guestproto.DisplayFailed, "the guest agent did not give the state of the display: "+cleanText(err.Error(), guestproto.MaxDisplayText)
		return st, nil
	}
	st.State = gs.State
	if !guestproto.ValidDisplayState(st.State) || st.State == guestproto.DisplayOff {
		// The daemon asked for a display, so off is not a valid answer
		// either.
		st.State = guestproto.DisplayFailed
	}
	st.Server = cleanText(gs.Server, guestproto.MaxDisplayText)
	st.Error = cleanText(gs.Error, guestproto.MaxDisplayText)
	st.Restarts = max(gs.Restarts, 0)
	return st, nil
}

// errNoDisplayServer tells that the guest agent has no display operations.
var errNoDisplayServer = errors.New("the guest agent has no display")

// hasDisplayFeature tells if the guest agent lists guestproto.FeatureDisplay.
// A changed client gives one more try.
func (rt *runtime) hasDisplayFeature(ctx context.Context) error {
	features, err := rt.guestFeatures(ctx)
	if errors.Is(err, errGuestChanged) {
		features, err = rt.guestFeatures(ctx)
	}
	if err != nil {
		return err
	}
	if !slices.Contains(features, guestproto.FeatureDisplay) {
		return errNoDisplayServer
	}
	return nil
}

// guestDisplayStatus asks the guest agent for the state of the display.
// The answer comes from the guest: the caller checks it.
func (rt *runtime) guestDisplayStatus(ctx context.Context) (guestproto.DisplayStatus, error) {
	if err := rt.hasDisplayFeature(ctx); err != nil {
		return guestproto.DisplayStatus{}, err
	}
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpDisplayStatus})
	if err != nil {
		if oldGuestText(err.Error()) {
			return guestproto.DisplayStatus{}, errNoDisplayServer
		}
		if rt.ctx.Err() != nil {
			return guestproto.DisplayStatus{}, backend.ErrNotRunning
		}
		return guestproto.DisplayStatus{}, err
	}
	if !resp.OK {
		return guestproto.DisplayStatus{}, errors.New(cleanText(resp.Error, guestproto.MaxDisplayText))
	}
	if resp.Display == nil {
		return guestproto.DisplayStatus{}, errors.New("the answer has no display state")
	}
	return *resp.Display, nil
}

// dialGuestDisplay opens a display stream to the VNC server of the guest
// on the forward session of the runtime. It returns when ctx ends.
func (rt *runtime) dialGuestDisplay(ctx context.Context) (net.Conn, error) {
	if err := rt.hasDisplayFeature(ctx); err != nil {
		return nil, err
	}
	c, err := rt.forwardClient(ctx)
	if err != nil {
		return nil, err
	}
	type result struct {
		st  net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		// Client.Stream has no context. The deadline of the call and
		// the end of the session limit it.
		st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpDisplayConnect})
		ch <- result{st, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			if oldGuestText(r.err.Error()) {
				return nil, errNoDisplayServer
			}
			if rt.ctx.Err() != nil {
				return nil, backend.ErrNotRunning
			}
			return nil, errors.New(cleanText(r.err.Error(), guestproto.MaxDisplayText))
		}
		return r.st, nil
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.st != nil {
				r.st.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

// dialDisplay implements Manager.DialDisplay.
func (m *manager) dialDisplay(ctx context.Context, key, client string) (net.Conn, *Error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if sb.Display.IsZero() {
		return nil, errDisplayOff(sb.Name)
	}
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return nil, xerr
	}
	// The organisation policy can change while the sandbox runs. A new
	// viewer needs a policy that allows the display now.
	if xerr := checkOrgDisplay(m.orgConstraints(), true); xerr != nil {
		xerr.Hint = orgHint
		return nil, xerr
	}
	run, err := rt.displayRun()
	if err != nil {
		return nil, errNotRunning(sb.Name)
	}
	if !run.acquire() {
		return nil, newError(CodeTooManyRequests, "Close a viewer of the sandbox, and try again.",
			"sandbox %s has %d open display viewers, the limit", sb.Name, display.MaxViewers)
	}
	st, err := rt.dialGuestDisplay(ctx)
	if err != nil {
		run.release()
		switch {
		case errors.Is(err, errNoDisplayServer):
			return nil, newError(CodeUnavailable, displayOldGuestHint, "the guest agent of sandbox %s has no display", sb.Name)
		case errors.Is(err, backend.ErrNotRunning):
			return nil, errNotRunning(sb.Name)
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, asError(err, CodeUnavailable)
		}
		var ge *Error
		if errors.As(err, &ge) {
			if ge.Code == CodeConflict && ge.Hint == oldGuestHint {
				// The guest agent cannot forward ports, so it is too
				// old for a display too.
				return nil, newError(CodeUnavailable, displayOldGuestHint, "the guest agent of sandbox %s has no display", sb.Name)
			}
			return nil, ge
		}
		// The guest error tells why the server is not ready. It went
		// through cleanText.
		return nil, newError(CodeUnavailable, "Check the display of the sandbox: sandpit inspect "+sb.Name,
			"cannot connect to the display of sandbox %s: %s", sb.Name, err.Error())
	}
	return &useConn{Conn: m.openDisplayConn(rt, run, sb, st, client), done: m.use(e)}, nil
}

// openDisplayConn wraps the guest stream st of a new viewer, sends the
// connected event, and closes the connection at the end of the runtime.
func (m *manager) openDisplayConn(rt *runtime, run *displayRunState, sb *Sandbox, st net.Conn, client string) *displayConn {
	c := &displayConn{
		Conn:    st,
		rt:      rt,
		run:     run,
		m:       m,
		id:      sb.ID,
		name:    sb.Name,
		viewer:  randHex(6),
		client:  cleanText(client, 128),
		started: time.Now(),
	}
	viewers := int(run.open.Load())
	m.log.Info("display viewer connected", "sandbox", sb.Name, "viewer", c.viewer, "client", c.client, "viewers", viewers)
	m.publishDisplay(c, events.TypeDisplayConnected, events.DisplayEvent{Viewers: viewers})
	// When the runtime already ended, the function runs at once in its
	// own goroutine, and finish can run before the assignment. So stop is
	// set under mu.
	stop := context.AfterFunc(rt.ctx, func() { _ = c.Close() })
	c.mu.Lock()
	c.stop = stop
	c.mu.Unlock()
	return c
}

// publishDisplay sends a display event for the connection c. ev has no
// sandbox, viewer and client: they come from c.
func (m *manager) publishDisplay(c *displayConn, typ string, ev events.DisplayEvent) {
	if m.bus == nil {
		return
	}
	ev.Sandbox, ev.Viewer, ev.Client = c.id, c.viewer, c.client
	m.bus.Publish(events.Event{Type: typ, Sandbox: c.name, Data: ev})
}

// displayRunState counts the open viewer connections of a running
// sandbox.
type displayRunState struct {
	open atomic.Int32
}

// acquire takes a viewer slot. It returns false when all
// display.MaxViewers slots are in use.
func (s *displayRunState) acquire() bool {
	for {
		n := s.open.Load()
		if n >= display.MaxViewers {
			return false
		}
		if s.open.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// release gives back a viewer slot.
func (s *displayRunState) release() { s.open.Add(-1) }

// displayRuns holds the displayRunState of each runtime that had a viewer.
// The runtime type has no field for it, so it is in this table. The end of
// the runtime removes its entry.
var displayRuns = struct {
	mu sync.Mutex
	m  map[*runtime]*displayRunState
}{m: map[*runtime]*displayRunState{}}

// displayRun returns the displayRunState of the runtime, and makes it at
// the first call. It returns backend.ErrNotRunning when the sessions of
// the runtime stopped.
func (rt *runtime) displayRun() (*displayRunState, error) {
	displayRuns.mu.Lock()
	defer displayRuns.mu.Unlock()
	if rt.ctx.Err() != nil {
		return nil, backend.ErrNotRunning
	}
	s := displayRuns.m[rt]
	if s == nil {
		s = &displayRunState{}
		displayRuns.m[rt] = s
		// When the context ends before this call returns, the function
		// waits for the lock, so the entry never stays.
		context.AfterFunc(rt.ctx, func() {
			displayRuns.mu.Lock()
			delete(displayRuns.m, rt)
			displayRuns.mu.Unlock()
		})
	}
	return s, nil
}

// displayViewers returns the number of open viewer connections of the
// runtime.
func (rt *runtime) displayViewers() int {
	displayRuns.mu.Lock()
	defer displayRuns.mu.Unlock()
	if s := displayRuns.m[rt]; s != nil {
		return int(s.open.Load())
	}
	return 0
}

// displayConn is an open viewer connection: a guest stream that counts
// its bytes. Close releases its slot and sends the disconnected event
// once.
type displayConn struct {
	net.Conn
	rt      *runtime
	run     *displayRunState
	m       *manager
	id      string
	name    string
	viewer  string
	client  string
	started time.Time

	// in counts the bytes to the guest, out the bytes from the guest.
	in, out atomic.Int64

	// mu guards stop, closing and err. stop removes the close at the end
	// of the runtime. err is the first error of a read or a write before
	// the close.
	mu      sync.Mutex
	stop    func() bool
	closing bool
	err     error
	once    sync.Once
}

// Read reads bytes of the guest. It counts them.
func (c *displayConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.out.Add(int64(n))
	c.noteErr(err)
	return n, err
}

// Write writes bytes to the guest. It counts them.
func (c *displayConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.in.Add(int64(n))
	c.noteErr(err)
	return n, err
}

// noteErr keeps the first error of a read or a write, other than the end
// of the stream, before the close.
func (c *displayConn) noteErr(err error) {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrDeadlineExceeded) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closing && c.err == nil {
		c.err = err
	}
}

// Close closes the guest stream. The first call releases the slot of the
// connection, writes the log line and sends the disconnected event.
func (c *displayConn) Close() error {
	c.mu.Lock()
	c.closing = true
	c.mu.Unlock()
	err := c.Conn.Close()
	c.once.Do(c.finish)
	return err
}

// finish ends the connection: it releases the slot, and reports the byte
// counts, the length and the error.
func (c *displayConn) finish() {
	c.mu.Lock()
	stop, err := c.stop, c.err
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	c.run.release()
	msg := ""
	switch {
	case c.rt.ctx.Err() != nil || c.rt.stopping.Load():
		// The end of the runtime closes the sessions before the close
		// of the connection, so a read or a write can fail first. In a
		// stop, the guest can also close the connection before the end
		// of the runtime.
		msg = "the sandbox stopped"
	case err != nil:
		// The errors of the stream come from the daemon, not from the
		// guest. They hold no RFB data.
		msg = cleanText(err.Error(), displayErrText)
	}
	in, out := c.in.Load(), c.out.Load()
	d := time.Since(c.started)
	viewers := int(c.run.open.Load())
	c.m.log.Info("display viewer disconnected", "sandbox", c.name, "viewer", c.viewer, "client", c.client,
		"viewers", viewers, "bytes_in", in, "bytes_out", out, "duration", d.Round(time.Millisecond).String(), "err", msg)
	c.m.publishDisplay(c, events.TypeDisplayDisconnected, events.DisplayEvent{
		Viewers:    viewers,
		BytesIn:    in,
		BytesOut:   out,
		DurationMS: max(d.Milliseconds(), 0),
		Error:      msg,
	})
}
