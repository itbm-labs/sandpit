// Package helperkit runs the helper protocol of a sandbox in a driver
// plug-in.
//
// The daemon talks to each running sandbox through a helper. The helper
// is a process that listens on a Unix socket in the runtime folder of the
// sandbox. It runs the user-space network stack of the sandbox, which is
// the only peer of the guest network card. It also answers the control
// requests of the daemon: status, stats and shutdown. The built-in drivers
// use the same protocol.
//
// A plug-in starts one helper for each sandbox, for example as a separate
// process. The Endpoints call of the plug-in gives the socket path to the
// daemon. Run does all the protocol work:
//
//   - It listens on Options.Socket with mode 0600. It accepts only
//     connections of the same user.
//   - It sends the Hello with the sandbox ID, the process ID and
//     Options.Backend. A new daemon connection replaces the old one.
//   - It runs the network stack on the guest link (Options.Link). Each
//     guest TCP connection and each DNS query goes to the daemon, which
//     applies the network policy. The stack drops all other traffic. While
//     the daemon is not connected, new TCP connections get a reset and DNS
//     queries get no answer.
//   - It answers the control requests with Options.Status, Options.Usage
//     and Options.Shutdown.
//
// The guest link carries Ethernet frames. Use LinkStream for a stream
// connection, for example vsock: each frame has a 2-byte big-endian length
// before it. Use LinkDgram for a connected Unix datagram socket: each
// datagram holds one frame. Use LinkTAP for a TAP device. LinkTAP needs
// Linux.
//
// Configure the guest network card with the values of GuestNetwork. All
// data from the guest is untrusted. The stack does not parse application
// data, and the daemon checks all data that it gets from the helper.
package helperkit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/gateway/netstack"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/peercred"
)

// Link selects the kind of the guest link.
type Link int

// Kinds of guest link.
const (
	// LinkStream is a stream connection, for example vsock. Each Ethernet
	// frame has a 2-byte big-endian length before it. A frame from the
	// guest with a length that is not 14 to 1514 bytes ends the
	// connection. Options.Conn and Helper.AttachConn give the connection.
	// This link works on all systems.
	LinkStream Link = iota + 1
	// LinkDgram is a connected Unix socket of type SOCK_DGRAM or
	// SOCK_SEQPACKET. Options.FD is its file descriptor. Each datagram
	// holds one Ethernet frame. This link works on Linux and macOS.
	LinkDgram
	// LinkTAP is a TAP device (IFF_TAP | IFF_NO_PI). Options.FD is its
	// file descriptor. This link needs Linux.
	LinkTAP
)

// String returns the name of the link kind.
func (l Link) String() string {
	switch l {
	case LinkStream:
		return "stream"
	case LinkDgram:
		return "dgram"
	case LinkTAP:
		return "tap"
	}
	return "unknown"
}

// State is the state of the guest.
type State string

// States of the guest.
const (
	StateRunning State = "running"
	StateStopped State = "stopped"
)

// Guest is the state of the guest, for the status request of the daemon.
type Guest struct {
	State State
	// PID is the process ID of the guest on the host, or 0.
	PID int
	// StartedAt is the start time of the guest. The zero time means the
	// start time of Run.
	StartedAt time.Time
}

// Sources of Usage.MemoryBytes. The daemon ignores a value with another
// source.
const (
	// MemorySourceCgroup is the memory counter of a cgroup that holds
	// only the processes of this sandbox.
	MemorySourceCgroup = helperproto.MemorySourceCgroup
	// MemorySourcePSS is the sum of the proportional set sizes of the
	// sandbox processes.
	MemorySourcePSS = helperproto.MemorySourcePSS
	// MemorySourceRSS is the resident set size of the process that holds
	// the guest memory.
	MemorySourceRSS = helperproto.MemorySourceRSS
)

// Sources of Usage.CPUNanos. The daemon ignores a value with another
// source.
const (
	// CPUSourceCgroup is the CPU time of a cgroup that holds only the
	// processes of this sandbox.
	CPUSourceCgroup = helperproto.CPUSourceCgroup
	// CPUSourceProc is the sum of the user and system times of the
	// sandbox processes.
	CPUSourceProc = helperproto.CPUSourceProc
	// CPUSourceRusage is the resource use of the process that runs the
	// virtual CPUs.
	CPUSourceRusage = helperproto.CPUSourceRusage
)

// Usage is the resource use of the sandbox on the host, for the stats
// request of the daemon. A zero value means "not known".
type Usage struct {
	MemoryBytes  int64
	MemorySource string
	CPUNanos     int64
	CPUSource    string
}

// Stats are the packet counters of the network stack.
type Stats struct {
	TCPFlows     uint64
	DNSQueries   uint64
	UDPDropped   uint64
	ICMPDropped  uint64
	OtherDropped uint64
	// LinkDropped counts the frames that the link dropped, for example
	// frames that are too short or too long. LinkTAP does not count them.
	LinkDropped uint64
}

// Network holds the fixed network values of the guest. All sandboxes use
// the same values, because each sandbox has its own gateway.
type Network struct {
	// Guest is the address and prefix of the guest network card.
	Guest netip.Prefix
	// Gateway is the address of the gateway. Make it the default route
	// and the DNS server of the guest.
	Gateway netip.Addr
	// GatewayMAC is the link address of the gateway.
	GatewayMAC string
	// MTU is the MTU of the guest link.
	MTU int
}

// GuestNetwork returns the network values of the guest.
func GuestNetwork() Network {
	return Network{
		Guest:      netip.PrefixFrom(netconf.GuestIP, netconf.GuestPrefixLen),
		Gateway:    netconf.GatewayIP,
		GatewayMAC: netconf.GatewayMAC,
		MTU:        netconf.MTU,
	}
}

// Limits and timeouts of the helper.
const (
	// DefaultStopTimeout is the time that the guest gets to stop when the
	// shutdown request of the daemon gives no time.
	DefaultStopTimeout = 10 * time.Second
	// MaxStopTimeout is the longest time that the guest gets to stop.
	MaxStopTimeout = 10 * time.Minute
	// maxSocketPath is the longest socket path. The limit of the system
	// can be lower, for example 104 bytes on macOS.
	maxSocketPath = 4096
	// maxBackend is the longest Options.Backend.
	maxBackend = 32
)

// controlTimeout limits the read of a control request and the write of
// its answer. A variable, so that tests can change it.
var controlTimeout = 10 * time.Second

// Options configure a helper.
type Options struct {
	// Socket is the absolute path of the helper socket, normally
	// helper.sock in the runtime folder of the sandbox. Run removes an
	// old socket at this path. It refuses to replace another kind of file.
	Socket string
	// SandboxID is the ID of the sandbox: 12 lower-case hexadecimal
	// characters.
	SandboxID string
	// Backend is the name of the driver plug-in, as in the settings of
	// the daemon. The daemon refuses a helper with another name.
	Backend string
	// VM tells the daemon that the guest is a virtual machine and that
	// the helper is its monitor.
	VM bool
	// Link is the kind of the guest link.
	Link Link
	// FD is the file descriptor of the guest link, for LinkDgram and
	// LinkTAP. The helper sets it to non-blocking mode. It does not close
	// it.
	FD int
	// Conn is the first connection of the guest link, for LinkStream. It
	// can be nil: the stack then drops the frames to the guest until
	// AttachConn gives it a connection. The helper owns Conn: it closes
	// Conn when the guest closes it and when Run returns.
	Conn net.Conn
	// MTU is the MTU of the guest link. 0 means GuestNetwork().MTU.
	MTU int
	// Status returns the state of the guest. Nil means that the guest
	// runs while the helper runs. It must return quickly.
	Status func() Guest
	// Usage returns the resource use of the sandbox. Nil means "not
	// known". It must return quickly.
	Usage func() Usage
	// Shutdown stops the guest. The daemon has already asked the guest
	// to power off. Shutdown waits until the guest has stopped, at most
	// until ctx ends, and then stops it by force. It returns nil when the
	// guest has stopped. Run returns after a successful Shutdown. Nil
	// means that the guest stops with the helper.
	Shutdown func(ctx context.Context) error
	// Logger gets the log of the helper. Nil discards it. The log never
	// has guest data.
	Logger *slog.Logger
}

// Helper is the helper of one sandbox.
type Helper struct {
	opts  Options
	log   *slog.Logger
	stack *netstack.Stack

	mu      sync.Mutex
	started bool
	sess    *helperproto.Session
	// startedAt is the start time of Run.
	startedAt time.Time

	// quit is closed after a successful shutdown request.
	quit     chan struct{}
	quitOnce sync.Once
}

// Run makes a helper with New and runs it until ctx ends or until the
// daemon asks it to shut down.
func Run(ctx context.Context, opts Options) error {
	h, err := New(opts)
	if err != nil {
		return err
	}
	return h.Run(ctx)
}

// New checks the options and makes the network stack on the guest link.
// It does not listen yet. With LinkStream, the helper owns Options.Conn
// also when New returns an error.
func New(opts Options) (*Helper, error) {
	if err := opts.check(); err != nil {
		if opts.Link == LinkStream && opts.Conn != nil {
			opts.Conn.Close()
		}
		return nil, err
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	h := &Helper{opts: opts, log: log, quit: make(chan struct{})}
	nopts := netstack.Options{
		TapFD:   -1,
		MTU:     opts.MTU,
		Session: h.session,
		Logger:  log,
	}
	switch opts.Link {
	case LinkStream:
		nopts.Link, nopts.Conn = netstack.LinkStream, opts.Conn
	case LinkDgram:
		nopts.Link, nopts.TapFD = netstack.LinkDgram, opts.FD
	case LinkTAP:
		nopts.Link, nopts.TapFD = netstack.LinkFDBased, opts.FD
	}
	st, err := netstack.New(nopts)
	if err != nil {
		return nil, fmt.Errorf("helperkit: %w", err)
	}
	h.stack = st
	// The stack owns the connection now.
	h.opts.Conn = nil
	return h, nil
}

// check checks the options.
func (o *Options) check() error {
	switch {
	case o.Socket == "" || len(o.Socket) > maxSocketPath || !filepath.IsAbs(o.Socket):
		return errors.New("helperkit: the socket path must be absolute")
	case !validID(o.SandboxID):
		return errors.New("helperkit: the sandbox ID must be 12 lower-case hexadecimal characters")
	case !validBackend(o.Backend):
		return errors.New("helperkit: the backend name must have 1 to 32 characters a-z, 0-9 and '-', and start with a letter")
	case o.MTU < 0:
		return errors.New("helperkit: the MTU must not be negative")
	}
	switch o.Link {
	case LinkStream:
	case LinkDgram, LinkTAP:
		if o.FD < 0 {
			return fmt.Errorf("helperkit: bad file descriptor %d for the %s link", o.FD, o.Link)
		}
		if o.Conn != nil {
			return fmt.Errorf("helperkit: the %s link does not use Conn", o.Link)
		}
	default:
		return fmt.Errorf("helperkit: unknown link kind %d", int(o.Link))
	}
	return nil
}

// validID tells if id is a sandbox ID: 12 lower-case hexadecimal
// characters.
func validID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validBackend tells if s is a valid driver name: the same rule as the
// plug-in names in the settings of the daemon.
func validBackend(s string) bool {
	if s == "" || len(s) > maxBackend || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// Stats returns the packet counters of the network stack.
func (h *Helper) Stats() Stats {
	s := h.stack.Stats()
	return Stats{
		TCPFlows:     s.TCPFlows,
		DNSQueries:   s.DNSQueries,
		UDPDropped:   s.UDPDropped,
		ICMPDropped:  s.ICMPDropped,
		OtherDropped: s.OtherDropped,
		LinkDropped:  s.LinkDropped,
	}
}

// AttachConn gives the stream link (LinkStream) a new connection to the
// guest, for example after the guest restarted its side. The helper owns
// c: it closes the connection that it used before. With another link, or
// after Run returned, AttachConn closes c and returns an error.
func (h *Helper) AttachConn(c net.Conn) error {
	if c == nil {
		return errors.New("helperkit: AttachConn needs a connection")
	}
	if h.opts.Link != LinkStream {
		c.Close()
		return fmt.Errorf("helperkit: the %s link takes no connection", h.opts.Link)
	}
	return h.stack.AttachConn(c)
}

// Run listens on the socket and serves the daemon and the guest link. It
// returns nil after a successful shutdown request of the daemon, and the
// error of ctx when ctx ends first. It removes the socket before it
// returns. Run can run only once.
func (h *Helper) Run(ctx context.Context) error {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return errors.New("helperkit: Run was already called")
	}
	h.started = true
	h.startedAt = time.Now()
	h.mu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	stackErr := make(chan error, 1)
	wg.Go(func() { stackErr <- h.stack.Run(ctx) })

	ln, err := h.listen()
	if err != nil {
		cancel()
		wg.Wait()
		return err
	}
	wg.Go(func() { h.acceptLoop(ctx, ln, &wg) })
	h.log.Info("helper started", "link", h.opts.Link.String())

	var result error
	select {
	case <-ctx.Done():
		result = ctx.Err()
	case <-h.quit:
	case err := <-stackErr:
		// The stack returns before ctx ends only when it cannot start.
		if err == nil {
			err = context.Cause(ctx)
		}
		result = fmt.Errorf("helperkit: %w", err)
	}
	cancel()
	ln.Close()
	h.mu.Lock()
	sess := h.sess
	h.sess = nil
	h.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
	wg.Wait()
	h.log.Info("helper stopped")
	return result
}

// listen listens on the socket. It accepts only connections of the same
// user.
func (h *Helper) listen() (net.Listener, error) {
	p := h.opts.Socket
	if fi, err := os.Lstat(p); err == nil {
		if fi.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("helperkit: %s exists and is not a socket", p)
		}
		if err := os.Remove(p); err != nil {
			return nil, fmt.Errorf("helperkit: remove the old socket: %w", err)
		}
	}
	ln, err := listenUnix(p)
	if err != nil {
		return nil, fmt.Errorf("helperkit: listen on %s: %w", p, err)
	}
	ln.SetUnlinkOnClose(true)
	return &peercred.Listener{Listener: ln, OnReject: func(err error) {
		h.log.Warn("connection refused", "err", err)
	}}, nil
}

// session returns the current daemon session, or nil.
func (h *Helper) session() *helperproto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sess
}

// acceptLoop accepts the daemon connections until the listener closes.
func (h *Helper) acceptLoop(ctx context.Context, ln net.Listener, wg *sync.WaitGroup) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			h.log.Warn("accept", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		wg.Go(func() { h.serveConn(ctx, conn, wg) })
	}
}

// serveConn runs one daemon session. A new session replaces the old one.
func (h *Helper) serveConn(ctx context.Context, conn net.Conn, wg *sync.WaitGroup) {
	// Close the connection when Run stops, also during the handshake.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	sess, err := helperproto.Server(conn, h.hello())
	if err != nil {
		conn.Close()
		return
	}
	h.mu.Lock()
	if ctx.Err() != nil {
		h.mu.Unlock()
		sess.Close()
		return
	}
	old := h.sess
	h.sess = sess
	h.mu.Unlock()
	if old != nil {
		old.Close()
	}
	for {
		hdr, st, err := sess.Accept()
		if err != nil {
			break
		}
		if hdr.Type != helperproto.TypeControl {
			st.Close()
			continue
		}
		wg.Go(func() { h.handleControl(ctx, st) })
	}
	h.mu.Lock()
	if h.sess == sess {
		h.sess = nil
	}
	h.mu.Unlock()
	sess.Close()
}

// hello returns the Hello for a new daemon connection.
func (h *Helper) hello() helperproto.Hello {
	hello := helperproto.Hello{
		SandboxID: h.opts.SandboxID,
		HelperPID: os.Getpid(),
		GuestPID:  h.guest().PID,
		Backend:   h.opts.Backend,
	}
	if h.opts.VM {
		hello.Features = []string{helperproto.FeatureVM}
	}
	return hello
}

// guest returns the checked state of the guest.
func (h *Helper) guest() Guest {
	g := Guest{State: StateRunning}
	if h.opts.Status != nil {
		g = h.opts.Status()
	}
	if g.State != StateStopped {
		g.State = StateRunning
	}
	if g.PID < 0 || g.PID > 1<<31-1 {
		g.PID = 0
	}
	if g.StartedAt.IsZero() {
		h.mu.Lock()
		g.StartedAt = h.startedAt
		h.mu.Unlock()
	}
	return g
}

// handleControl answers one control request.
func (h *Helper) handleControl(ctx context.Context, st net.Conn) {
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(controlTimeout))
	var req helperproto.ControlRequest
	if err := helperproto.ReadJSON(st, &req); err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	resp, quit := h.control(ctx, req)
	_ = st.SetWriteDeadline(time.Now().Add(controlTimeout))
	_ = helperproto.WriteJSON(st, resp)
	if quit {
		st.Close()
		h.quitOnce.Do(func() { close(h.quit) })
	}
}

// control answers a control request. It returns true when the helper
// must stop after the answer.
func (h *Helper) control(ctx context.Context, req helperproto.ControlRequest) (helperproto.ControlResponse, bool) {
	switch req.Op {
	case helperproto.OpStatus:
		g := h.guest()
		return helperproto.ControlResponse{OK: true, State: string(g.State), GuestPID: g.PID, StartedAt: g.StartedAt.Unix()}, false
	case helperproto.OpStats:
		s := h.Stats()
		resp := helperproto.ControlResponse{OK: true, TCPFlows: s.TCPFlows, DNSQueries: s.DNSQueries,
			UDPDropped: s.UDPDropped, ICMPDropped: s.ICMPDropped, OtherDropped: s.OtherDropped + s.LinkDropped}
		if h.opts.Usage != nil {
			u := h.opts.Usage()
			if u.MemoryBytes > 0 && knownMemorySource(u.MemorySource) {
				resp.MemoryBytes, resp.MemorySource = u.MemoryBytes, u.MemorySource
			}
			if u.CPUNanos > 0 && knownCPUSource(u.CPUSource) {
				resp.CPUNanos, resp.CPUSource = u.CPUNanos, u.CPUSource
			}
		}
		return resp, false
	case helperproto.OpShutdown:
		timeout := StopTimeout(req.TimeoutMS)
		h.log.Info("shutdown requested", "timeout", timeout.String())
		if h.opts.Shutdown != nil {
			sctx, cancel := context.WithTimeout(ctx, timeout)
			err := h.opts.Shutdown(sctx)
			cancel()
			if err != nil {
				h.log.Warn("the guest did not stop", "err", err)
				return helperproto.ControlResponse{OK: false, Error: "the guest did not stop"}, false
			}
		}
		return helperproto.ControlResponse{OK: true, State: string(StateStopped)}, true
	default:
		return helperproto.ControlResponse{OK: false, Error: "unknown control operation"}, false
	}
}

// StopTimeout returns the stop time for the TimeoutMS of a shutdown
// request: DefaultStopTimeout for 0 or less, and at most MaxStopTimeout.
func StopTimeout(ms int) time.Duration {
	if ms <= 0 {
		return DefaultStopTimeout
	}
	if int64(ms) > int64(MaxStopTimeout/time.Millisecond) {
		return MaxStopTimeout
	}
	return time.Duration(ms) * time.Millisecond
}

func knownMemorySource(s string) bool {
	switch s {
	case MemorySourceCgroup, MemorySourcePSS, MemorySourceRSS:
		return true
	}
	return false
}

func knownCPUSource(s string) bool {
	switch s {
	case CPUSourceCgroup, CPUSourceProc, CPUSourceRusage:
		return true
	}
	return false
}
