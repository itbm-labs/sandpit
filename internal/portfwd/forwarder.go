package portfwd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/neterr"
)

// Limits of a Forwarder.
const (
	// MaxConns is the largest number of open connections of one sandbox,
	// for all its mappings. The Forwarder resets each connection over the
	// limit at once.
	MaxConns = 256
	// DialTimeout is the time limit to open a guest stream for a
	// connection. A connection has no idle time limit, because a
	// connection of a development server (for example a WebSocket) can
	// stay open for a long time without data. The guest agent answers in
	// some seconds, but it can wait longer for a container that the Docker
	// Engine of the sandbox is about to start.
	DialTimeout = 30 * time.Second
)

// warnEvery is the shortest time between two warnings about refused
// connections.
const warnEvery = 10 * time.Second

// State is the state of a mapping. The API uses the same values.
type State string

// States of a mapping. A Forwarder gives StateListening and StateFailed.
// The daemon gives StateStopped for a mapping of a sandbox that does not
// run.
const (
	StateListening State = "listening"
	StateStopped   State = "stopped"
	StateFailed    State = "failed"
)

// GuestConn is one stream to a TCP port of the guest.
// *guestproto.ForwardConn satisfies it.
//
// Read returns io.EOF after the guest closed its write side. Any other
// error of Read or Write is an abort. CloseWrite tells the guest that the
// host sends no more data. Close ends the stream. It also stops a Read or
// a Write that waits.
type GuestConn interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	CloseWrite() error
	Close() error
}

// Dialer opens guest streams for a Forwarder. The daemon implements it
// with an OpPortForward call of the guest agent.
type Dialer interface {
	// DialGuestPort opens a stream to TCP port port of the guest. It must
	// return when ctx ends. An error text can come from the guest.
	DialGuestPort(ctx context.Context, port uint16) (GuestConn, error)
}

// DialerFunc is a function that implements Dialer.
type DialerFunc func(ctx context.Context, port uint16) (GuestConn, error)

// DialGuestPort calls f.
func (f DialerFunc) DialGuestPort(ctx context.Context, port uint16) (GuestConn, error) {
	return f(ctx, port)
}

// Options change a Forwarder.
type Options struct {
	// Listen opens a TCP listener. The network is "tcp4" for an IPv4
	// address, "tcp6" for an IPv6 address, and "tcp" for ::, so that a
	// listener on :: also accepts IPv4 connections. Nil means the Listen
	// method of a zero net.ListenConfig, which sets SO_REUSEADDR and
	// TCP keepalive. Tests replace it.
	Listen func(ctx context.Context, network, address string) (net.Listener, error)
	// Logger gets one debug line for each connection and a warning when
	// the Forwarder refuses connections over MaxConns. Nil means no log.
	// The daemon adds the sandbox name to it.
	Logger *slog.Logger
	// OnFailure, if it is not nil, is called when a listener stops
	// because of an error. The mapping is then in StateFailed. OnFailure
	// must return quickly, and it must not call Close or CloseAll.
	OnFailure func(Status)
}

// Status is the live state of a mapping of a Forwarder.
type Status struct {
	Mapping
	// State is StateListening or StateFailed.
	State State
	// Err is the cause of StateFailed. It is nil in StateListening.
	Err error
	// Connections is the number of open connections.
	Connections int
	// Transient is true for a mapping from OpenTransient.
	Transient bool
}

// Forwarder forwards the host connections of the mappings of one running
// sandbox to the guest. The daemon makes one Forwarder for each start of a
// sandbox, and closes it with CloseAll when the sandbox stops.
//
// A Forwarder is safe for concurrent use.
type Forwarder struct {
	dialer    Dialer
	listen    func(ctx context.Context, network, address string) (net.Listener, error)
	log       *slog.Logger
	onFailure func(Status)

	// The limits. Tests change them.
	maxMappings int
	maxConns    int
	dialTimeout time.Duration

	// opMu serialises Open, Close and CloseAll.
	opMu sync.Mutex

	mu       sync.Mutex
	closed   bool
	entries  map[netip.AddrPort]*entry
	nconns   int       // open connections of all entries
	refused  int       // connections over the limit since the last warning
	lastWarn time.Time // the time of the last warning
}

// entry is one mapping of a Forwarder.
type entry struct {
	m         Mapping
	transient bool

	ctx    context.Context // ends at Close; dials use it
	cancel context.CancelFunc

	// The fields below are guarded by Forwarder.mu.
	closed bool
	state  State
	err    error
	ln     net.Listener // nil when the state is not StateListening
	conns  map[*hostConn]struct{}

	// wg counts the accept loop and the connections.
	wg sync.WaitGroup
}

// NewForwarder returns a Forwarder that opens guest streams with d. d must
// not be nil.
func NewForwarder(d Dialer, opts Options) *Forwarder {
	if d == nil {
		panic("portfwd: NewForwarder needs a Dialer")
	}
	f := &Forwarder{
		dialer:      d,
		listen:      opts.Listen,
		log:         opts.Logger,
		onFailure:   opts.OnFailure,
		maxMappings: MaxMappings,
		maxConns:    MaxConns,
		dialTimeout: DialTimeout,
		entries:     make(map[netip.AddrPort]*entry),
	}
	if f.listen == nil {
		var lc net.ListenConfig
		f.listen = lc.Listen
	}
	if f.log == nil {
		f.log = slog.New(slog.DiscardHandler)
	}
	return f
}

// Open validates m (see Mapping.Validate) and opens a listener on its host
// address at once, so that the caller gets the error of the bind. Then the
// Forwarder accepts connections. It opens a guest stream for each one.
//
// When the Forwarder has the same mapping (see Mapping.SameAs), Open does
// not open a second listener. If the mapping is in StateFailed, Open tries
// the bind again.
//
// Open returns an error that wraps ErrConflict when m overlaps another
// mapping of the Forwarder (see Mapping.Overlaps), and when the Forwarder
// already has MaxMappings mappings that are not transient. Then Open
// changes nothing.
//
// When the bind fails, the Forwarder keeps m in StateFailed with the
// error, and Status shows it. Call Open again to try the bind again, or
// Close to remove m. The error is an *Error by the errno of the bind:
// EADDRINUSE wraps ErrConflict, EACCES and EPERM wrap ErrForbidden, and
// EADDRNOTAVAIL and EAFNOSUPPORT wrap ErrInvalid.
func (f *Forwarder) Open(ctx context.Context, m Mapping) error {
	return f.open(ctx, m, false)
}

// OpenTransient is the same as Open, but Status marks the mapping as
// Transient. The daemon does not save a transient mapping, for example
// the redirect port of a login. Open of the same mapping makes it a normal
// mapping. OpenTransient of a normal mapping changes nothing. The
// transient mappings do not count in MaxMappings: the Forwarder has at
// most MaxTransient of them.
func (f *Forwarder) OpenTransient(ctx context.Context, m Mapping) error {
	return f.open(ctx, m, true)
}

func (f *Forwarder) open(ctx context.Context, m Mapping, transient bool) error {
	m, err := m.Validate()
	if err != nil {
		return err
	}
	// opMu keeps the entries the same until the end of open. Only the
	// state of an entry can change.
	f.opMu.Lock()
	defer f.opMu.Unlock()

	addr := m.HostAddr()
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return ErrClosed
	}
	e := f.entries[addr]
	switch {
	case e != nil && !e.m.SameAs(m):
		f.mu.Unlock()
		return errConflict("Remove the old port first.",
			"the host address %s already forwards to guest port %d of this sandbox", addr, e.m.GuestPort)
	case e != nil:
		if !transient {
			e.transient = false
		}
		listening := e.state == StateListening
		f.mu.Unlock()
		if listening {
			return nil
		}
	default:
		// Transient mappings have their own limit, MaxTransient, as in
		// the Registry. So a login does not take the place of a
		// published port, and a published port does not take the place
		// of a login.
		n := 0
		for a, o := range f.entries {
			if o.m.Overlaps(m) {
				f.mu.Unlock()
				return errConflict("Remove the old port first.",
					"the host address %s overlaps %s, which this sandbox already publishes", addr, a)
			}
			if o.transient == transient {
				n++
			}
		}
		switch {
		case transient && n >= MaxTransient:
			f.mu.Unlock()
			return errConflict("Wait until a login of the sandbox ends.",
				"the sandbox already has %d transient ports, the maximum", MaxTransient)
		case !transient && n >= f.maxMappings:
			f.mu.Unlock()
			return errConflict("Remove a port first.",
				"the sandbox already has %d published ports, the maximum", f.maxMappings)
		}
		f.mu.Unlock()
		e = &entry{m: m, transient: transient, state: StateFailed, conns: make(map[*hostConn]struct{})}
		e.ctx, e.cancel = context.WithCancel(context.Background())
	}

	ln, err := f.listen(ctx, listenNetwork(addr.Addr()), addr.String())
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries[addr] = e
	if err != nil {
		err = listenError(addr, err)
		e.state, e.err = StateFailed, err
		return err
	}
	e.state, e.err, e.ln = StateListening, nil, ln
	e.wg.Add(1)
	go f.accept(e, ln)
	return nil
}

// listenNetwork returns the network of a listener on ip.
func listenNetwork(ip netip.Addr) string {
	switch {
	case ip.Is4():
		return "tcp4"
	case ip.IsUnspecified():
		// Go makes a dual-stack listener for "tcp" and an unspecified
		// address.
		return "tcp"
	}
	return "tcp6"
}

// Close closes the listener of the mapping on hostIP and hostPort, and
// resets its open connections. A zero hostIP means DefaultHostIP. It
// reports whether the Forwarder had that mapping. Close returns when all
// goroutines of the mapping have ended.
func (f *Forwarder) Close(hostIP netip.Addr, hostPort uint16) bool {
	addr := Mapping{HostIP: hostIP, HostPort: hostPort}.HostAddr()
	f.opMu.Lock()
	defer f.opMu.Unlock()
	f.mu.Lock()
	e := f.entries[addr]
	delete(f.entries, addr)
	f.mu.Unlock()
	if e == nil {
		return false
	}
	f.shut(e)
	return true
}

// CloseAll closes all listeners and resets all open connections. After
// CloseAll, Open returns ErrClosed. CloseAll returns when all goroutines
// of the Forwarder have ended. A second call does nothing.
func (f *Forwarder) CloseAll() {
	f.opMu.Lock()
	defer f.opMu.Unlock()
	f.mu.Lock()
	f.closed = true
	entries := f.entries
	f.entries = make(map[netip.AddrPort]*entry)
	f.mu.Unlock()
	for _, e := range entries {
		f.shut(e)
	}
}

// shut closes the listener and the connections of e, and waits for its
// goroutines. e is no longer in f.entries.
func (f *Forwarder) shut(e *entry) {
	e.cancel()
	f.mu.Lock()
	e.closed = true
	ln := e.ln
	e.ln = nil
	conns := make([]*hostConn, 0, len(e.conns))
	for c := range e.conns {
		conns = append(conns, c)
	}
	f.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		c.abort("the port was closed")
	}
	e.wg.Wait()
}

// Status returns the state of each mapping, sorted by host address and
// port.
func (f *Forwarder) Status() []Status {
	f.mu.Lock()
	out := make([]Status, 0, len(f.entries))
	for _, e := range f.entries {
		out = append(out, e.status())
	}
	f.mu.Unlock()
	slices.SortFunc(out, func(a, b Status) int { return a.HostAddr().Compare(b.HostAddr()) })
	return out
}

// status returns the Status of e. The caller holds Forwarder.mu.
func (e *entry) status() Status {
	return Status{Mapping: e.m, State: e.state, Err: e.err, Connections: len(e.conns), Transient: e.transient}
}

// accept accepts the connections of ln until ln is closed.
func (f *Forwarder) accept(e *entry, ln net.Listener) {
	defer e.wg.Done()
	var delay time.Duration
	for {
		c, err := ln.Accept()
		if err != nil {
			if e.ctx.Err() != nil {
				return
			}
			if temporary(err) {
				delay = min(max(2*delay, 5*time.Millisecond), time.Second)
				t := time.NewTimer(delay)
				select {
				case <-t.C:
					continue
				case <-e.ctx.Done():
					t.Stop()
					return
				}
			}
			f.failed(e, ln, err)
			return
		}
		delay = 0
		f.handle(e, c)
	}
}

// temporary reports whether an error of Accept can go away, so that the
// accept loop tries again.
func temporary(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return neterr.Is(err, syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED)
}

// failed puts e in StateFailed after an error of Accept on ln, and calls
// OnFailure. The open connections stay.
func (f *Forwarder) failed(e *entry, ln net.Listener, err error) {
	_ = ln.Close()
	f.mu.Lock()
	if e.closed || e.ln != ln {
		f.mu.Unlock()
		return
	}
	e.ln = nil
	e.state = StateFailed
	e.err = fmt.Errorf("the listener on %s stopped: %w", e.m.HostAddr(), err)
	st := e.status()
	f.mu.Unlock()
	f.log.Warn("port listener stopped", "host", e.m.HostAddr().String(), "guest_port", e.m.GuestPort,
		"error", cleanText(err.Error(), 256))
	if f.onFailure != nil {
		f.onFailure(st)
	}
}

// handle starts the forward of one accepted connection, or resets it when
// the limit is full or e is closed.
func (f *Forwarder) handle(e *entry, c net.Conn) {
	hc := &hostConn{c: c}
	f.mu.Lock()
	switch {
	case e.closed:
		f.mu.Unlock()
		reset(c)
		return
	case f.nconns >= f.maxConns:
		f.refused++
		warn := time.Since(f.lastWarn) >= warnEvery
		refused := f.refused
		if warn {
			f.lastWarn = time.Now()
			f.refused = 0
		}
		f.mu.Unlock()
		reset(c)
		if warn {
			f.log.Warn("port connection refused: the sandbox has too many open connections",
				"host", e.m.HostAddr().String(), "limit", f.maxConns, "refused", refused)
		}
		return
	}
	f.nconns++
	e.conns[hc] = struct{}{}
	e.wg.Add(1)
	f.mu.Unlock()
	go f.serve(e, hc)
}

// serve forwards one host connection to the guest.
func (f *Forwarder) serve(e *entry, hc *hostConn) {
	defer e.wg.Done()
	defer func() {
		f.mu.Lock()
		delete(e.conns, hc)
		f.nconns--
		f.mu.Unlock()
	}()
	start := time.Now()
	ctx, cancel := context.WithTimeout(e.ctx, f.dialTimeout)
	g, err := f.dialer.DialGuestPort(ctx, e.m.GuestPort)
	cancel()
	if err != nil {
		hc.abort("cannot open the guest stream: " + err.Error())
		f.logConn(e, hc, 0, 0, start)
		return
	}
	if !hc.setGuest(g) {
		// Close or CloseAll reset the connection during the dial.
		_ = g.Close()
		f.logConn(e, hc, 0, 0, start)
		return
	}

	var toGuest int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		var err error
		toGuest, err = io.Copy(g, hc.c)
		if err == nil {
			// The host client closed its write side.
			err = g.CloseWrite()
		}
		if err != nil {
			hc.abort("host to guest: " + err.Error())
		}
	}()
	toHost, err := io.Copy(hc.c, g)
	if err == nil {
		// The guest closed its write side.
		err = closeWrite(hc.c)
	}
	if err != nil {
		hc.abort("guest to host: " + err.Error())
	}
	<-done
	_ = g.Close()
	_ = hc.c.Close()
	f.logConn(e, hc, toGuest, toHost, start)
}

// logConn writes the debug line of a connection. It has no data of the
// connection.
func (f *Forwarder) logConn(e *entry, hc *hostConn, toGuest, toHost int64, start time.Time) {
	end := hc.reason()
	if end == "" {
		end = "closed"
	}
	f.log.Debug("port connection", "host", e.m.HostAddr().String(), "guest_port", e.m.GuestPort,
		"bytes_to_guest", toGuest, "bytes_to_host", toHost, "duration", time.Since(start).Round(time.Millisecond),
		"end", cleanText(end, 256))
}

// hostConn is one accepted host connection.
type hostConn struct {
	c net.Conn

	mu    sync.Mutex
	g     GuestConn // nil until the dial is done
	cut   bool      // abort was called
	cause string    // the first reason of abort
}

// setGuest records the guest stream of hc. It returns false when hc was
// reset during the dial.
func (hc *hostConn) setGuest(g GuestConn) bool {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.cut {
		return false
	}
	hc.g = g
	return true
}

// abort resets the host connection and closes the guest stream, so that
// both peers see the abort. Only the first reason is kept.
func (hc *hostConn) abort(reason string) {
	hc.mu.Lock()
	first := !hc.cut
	if first {
		hc.cut, hc.cause = true, reason
	}
	g := hc.g
	hc.mu.Unlock()
	if !first {
		return
	}
	reset(hc.c)
	if g != nil {
		_ = g.Close()
	}
}

// reason returns the reason of the abort, or "".
func (hc *hostConn) reason() string {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	return hc.cause
}

// reset closes c with a TCP reset (SO_LINGER 0), so that the client sees
// an error and not a normal end of the data.
func reset(c net.Conn) {
	if l, ok := c.(interface{ SetLinger(sec int) error }); ok {
		_ = l.SetLinger(0)
	}
	_ = c.Close()
}

// closeWrite closes the write side of c, so that the client reads the end
// of the data.
func closeWrite(c net.Conn) error {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}
