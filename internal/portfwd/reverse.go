package portfwd

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/neterr"
)

// Reverse forwards.
//
// A reverse forward makes a service on the loopback address of the host
// available on a loopback port of the guest. It is the host-port@1
// capability of a kit. The guest agent listens on 127.0.0.1:GuestPort, and
// the daemon connects to the host service on HostPort. The daemon keeps
// one guestproto.OpPortReverse call open for each port:
//
//  1. The daemon opens the call. The guest answers at once: OK when it
//     listens on the port, OK false when it cannot.
//  2. When a guest program connects (TCP), or when a datagram comes from
//     a new source address (UDP), the guest writes a second Response
//     frame. Then the stream carries that one connection or flow, and the
//     daemon opens the next call for the port.
//
// A TCP stream carries forward frames (guestproto.ForwardConn), as a port
// forward does. A UDP stream carries datagram frames. They have the frame
// header of the forward frames:
//
//   - A FrameFwdData frame holds one datagram of 0 to MaxReverseFrame
//     bytes. A frame with no data is an empty datagram.
//   - A FrameFwdCloseWrite frame with no data ends the flow. Then the
//     sender closes the stream.
//
// WriteDatagram, WriteDatagramEnd and ReadDatagram write and read these
// frames. ReadDatagram refuses a frame of another type, a datagram that is
// too large, and data in an end frame.
//
// A Reverser holds the reverse forwards of one start of a sandbox. For
// each guest connection it:
//
//   - calls ReverseOptions.Check, which can deny the connection, for
//     example when the approved permissions of the sandbox do not have
//     the mapping any more,
//   - connects to the host service on the loopback address of the family
//     of the mapping: 127.0.0.1 for ipv4, ::1 for ipv6. For dual, it
//     tries 127.0.0.1 and then ::1 for TCP, and uses 127.0.0.1 for UDP,
//   - copies the data, and calls ReverseOptions.Done at the end with the
//     byte counts and the reason of the end.
//
// A denied connection or a failed connect aborts the stream, so that the
// guest resets the guest connection. Thus a guest program sees an error,
// and it can try again later: the service does not have to run when the
// sandbox starts. A UDP flow ends after ReverseIdle with no datagram in
// either direction.
//
// The Reverser does not read the data of a connection, and its log lines,
// errors and results never contain it.

// Limits of a Reverser.
const (
	// MaxReverseMappings is the largest number of reverse forwards of one
	// sandbox.
	MaxReverseMappings = 64
	// MaxReverseConns is the largest number of open connections and UDP
	// flows of one sandbox, for all its reverse forwards. The Reverser
	// aborts each one over the limit at once.
	MaxReverseConns = 256
	// ReverseIdle ends a UDP flow with no datagram in either direction
	// for this time.
	ReverseIdle = time.Minute
	// ReverseDialTimeout limits the time to connect to the host service.
	ReverseDialTimeout = 5 * time.Second
)

// The address families of a ReverseMapping.
const (
	FamilyIPv4 = "ipv4"
	FamilyIPv6 = "ipv6"
	FamilyDual = "dual"
)

// reverseRetryMax is the longest wait before the Reverser opens a call
// again after an error.
const reverseRetryMax = 5 * time.Second

// The loopback addresses of the host.
var (
	hostLoopback4 = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	hostLoopback6 = netip.IPv6Loopback()
)

// ErrReverseFrame tells that a datagram frame is not correct. The errors
// of ReadDatagram wrap it, except the errors of the reader.
var ErrReverseFrame = errors.New("bad datagram frame")

// datagramHeader is the length of the header of a datagram frame: the
// 4-byte length of the type and the data, and the type byte.
const datagramHeader = 5

// WriteDatagram writes p as one datagram frame in one Write call. p can be
// empty. A p with more than guestproto.MaxReverseFrame bytes gives an
// error that wraps ErrReverseFrame, and WriteDatagram writes nothing.
func WriteDatagram(w io.Writer, p []byte) error {
	if len(p) > guestproto.MaxReverseFrame {
		return fmt.Errorf("%w: a datagram of %d bytes is larger than %d", ErrReverseFrame, len(p), guestproto.MaxReverseFrame)
	}
	buf := make([]byte, datagramHeader+len(p))
	binary.BigEndian.PutUint32(buf, uint32(1+len(p)))
	buf[4] = guestproto.FrameFwdData
	copy(buf[datagramHeader:], p)
	_, err := w.Write(buf)
	return err
}

// smallUDPBuffer tells that the send buffer of a UDP socket is small by
// default. On macOS it has 9216 bytes (net.inet.udp.maxdgram), and a larger
// datagram fails with EMSGSIZE. It is a variable for the tests.
var smallUDPBuffer = runtime.GOOS == "darwin" || runtime.GOOS == "ios"

// growUDPBuffer makes the send buffer of the UDP connection c large enough
// for each datagram of a frame. When it cannot, only a large datagram is
// lost.
func growUDPBuffer(c net.Conn) {
	if b, ok := c.(interface{ SetWriteBuffer(int) error }); ok && smallUDPBuffer {
		_ = b.SetWriteBuffer(guestproto.MaxReverseFrame)
	}
}

// WriteDatagramEnd writes the frame that ends a flow.
func WriteDatagramEnd(w io.Writer) error {
	_, err := w.Write([]byte{0, 0, 0, 1, guestproto.FrameFwdCloseWrite})
	return err
}

// ReadDatagram reads one datagram frame. It puts the datagram in buf, and
// returns a slice of buf. buf must have space for
// guestproto.MaxReverseFrame bytes. ReadDatagram returns io.EOF after the
// frame that ends the flow, and io.ErrUnexpectedEOF when the stream ends
// with no such frame or in a frame. A frame that is not correct gives an
// error that wraps ErrReverseFrame.
func ReadDatagram(r io.Reader, buf []byte) ([]byte, error) {
	var h [datagramHeader]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[:4])
	if n == 0 {
		return nil, fmt.Errorf("%w: a frame with no type", ErrReverseFrame)
	}
	data := n - 1
	switch h[4] {
	case guestproto.FrameFwdData:
		if data > guestproto.MaxReverseFrame {
			return nil, fmt.Errorf("%w: a datagram of %d bytes is larger than %d", ErrReverseFrame, data, guestproto.MaxReverseFrame)
		}
		if uint32(len(buf)) < data {
			return nil, fmt.Errorf("%w: the buffer has space for %d bytes, not %d", ErrReverseFrame, len(buf), data)
		}
		if _, err := io.ReadFull(r, buf[:data]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		return buf[:data], nil
	case guestproto.FrameFwdCloseWrite:
		if data != 0 {
			return nil, fmt.Errorf("%w: an end frame with %d bytes of data", ErrReverseFrame, data)
		}
		return nil, io.EOF
	default:
		return nil, fmt.Errorf("%w: unknown frame type %d", ErrReverseFrame, h[4])
	}
}

// ReverseMapping makes a host loopback service available in the guest.
type ReverseMapping struct {
	// Proto is guestproto.ReverseTCP or guestproto.ReverseUDP.
	Proto string
	// GuestPort is the port on 127.0.0.1 in the guest.
	GuestPort uint16
	// HostPort is the port of the service on the loopback address of the
	// host.
	HostPort uint16
	// Family is FamilyIPv4, FamilyIPv6 or FamilyDual. Empty means
	// FamilyIPv4.
	Family string
}

// Validate checks m and returns its normal form, with the default family.
// The error wraps ErrInvalid.
func (m ReverseMapping) Validate() (ReverseMapping, error) {
	switch m.Proto {
	case guestproto.ReverseTCP, guestproto.ReverseUDP:
	default:
		return m, errInvalid("Use tcp or udp.", "the protocol %q of a host port is not tcp or udp", cleanText(m.Proto, 16))
	}
	if m.GuestPort == 0 || m.HostPort == 0 {
		return m, errInvalid("Use ports from 1 to 65535.", "a host port mapping has port 0")
	}
	switch m.Family {
	case "":
		m.Family = FamilyIPv4
	case FamilyIPv4, FamilyIPv6, FamilyDual:
	default:
		return m, errInvalid("Use ipv4, ipv6 or dual.", "the address family %q of a host port is not ipv4, ipv6 or dual", cleanText(m.Family, 16))
	}
	return m, nil
}

// String returns m in the form of the permission surface of a kit:
// HOST->GUEST/PROTO/FAMILY, for example "5432->15432/tcp/ipv4".
func (m ReverseMapping) String() string {
	fam := m.Family
	if fam == "" {
		fam = FamilyIPv4
	}
	return fmt.Sprintf("%d->%d/%s/%s", m.HostPort, m.GuestPort, m.Proto, fam)
}

// key is the guest listener of m.
func (m ReverseMapping) key() reverseKey { return reverseKey{proto: m.Proto, port: m.GuestPort} }

// reverseKey is a guest listener: a protocol and a port.
type reverseKey struct {
	proto string
	port  uint16
}

// hostAddrs returns the host addresses to try for a connection of m, in
// sequence. For UDP the Reverser cannot see if a service listens, so it
// uses only the first address.
func (m ReverseMapping) hostAddrs() []netip.AddrPort {
	a4 := netip.AddrPortFrom(hostLoopback4, m.HostPort)
	a6 := netip.AddrPortFrom(hostLoopback6, m.HostPort)
	switch m.Family {
	case FamilyIPv6:
		return []netip.AddrPort{a6}
	case FamilyDual:
		if m.Proto == guestproto.ReverseUDP {
			return []netip.AddrPort{a4}
		}
		return []netip.AddrPort{a4, a6}
	}
	return []netip.AddrPort{a4}
}

// ReverseDialer opens guestproto.OpPortReverse calls for a Reverser. The
// daemon implements it with the guest agent session of the sandbox.
type ReverseDialer interface {
	// ListenReverse writes an OpPortReverse request for req. It returns
	// the stream after the first Response frame, when that frame is OK:
	// the guest listens on the port. An OK false gives an error with the
	// text of the guest. ListenReverse must return when ctx ends.
	ListenReverse(ctx context.Context, req guestproto.PortReverse) (net.Conn, error)
}

// ReverseDialerFunc is a function that implements ReverseDialer.
type ReverseDialerFunc func(ctx context.Context, req guestproto.PortReverse) (net.Conn, error)

// ListenReverse calls f.
func (f ReverseDialerFunc) ListenReverse(ctx context.Context, req guestproto.PortReverse) (net.Conn, error) {
	return f(ctx, req)
}

// ReverseResult tells how one guest connection or UDP flow ended. It has
// no data of the connection.
type ReverseResult struct {
	// Mapping is the mapping of the connection.
	Mapping ReverseMapping
	// Addr is the host address of the connect. When the connect failed,
	// it is the last address that the Reverser tried. When Check denied
	// the connection, it is the address that Check denied.
	Addr netip.AddrPort
	// Denied is the error of ReverseOptions.Check, or nil.
	Denied error
	// Failed tells why the connection could not start, for example
	// because no service listens on the host port. It is empty when the
	// connection started or when Check denied it.
	Failed string
	// End tells how the connection ended after it started, for example
	// "closed" or "idle". It is empty when it did not start.
	End string
	// BytesToHost and BytesToGuest count the data in each direction.
	BytesToHost, BytesToGuest int64
	// Start is the time of the guest connection, and Duration its
	// length.
	Start    time.Time
	Duration time.Duration
}

// ReverseOptions change a Reverser.
type ReverseOptions struct {
	// Check decides on one guest connection of m before the Reverser
	// connects to addr. A nil error allows the connection. An error
	// denies it: the Reverser aborts the stream, and ReverseResult.Denied
	// has the error. Nil allows all connections. Check must return
	// quickly.
	Check func(m ReverseMapping, addr netip.AddrPort) error
	// Done gets the result of each guest connection and flow, also of a
	// denied one. It can be nil. Done must return quickly.
	Done func(ReverseResult)
	// Dial connects to the host service. The network is "tcp4", "tcp6",
	// "udp4" or "udp6". Nil means the DialContext method of a zero
	// net.Dialer. Tests replace it.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Logger gets one debug line for each connection and warnings about
	// calls that fail. Nil means no log. The daemon adds the sandbox name
	// to it.
	Logger *slog.Logger
}

// Reverser holds the reverse forwards of one running sandbox. The daemon
// makes one Reverser for each start of a sandbox, and closes it with
// CloseAll when the sandbox stops.
//
// A Reverser is safe for concurrent use.
type Reverser struct {
	dialer ReverseDialer
	check  func(ReverseMapping, netip.AddrPort) error
	done   func(ReverseResult)
	dial   func(ctx context.Context, network, address string) (net.Conn, error)
	log    *slog.Logger

	// The limits. Tests change them.
	maxConns    int
	idle        time.Duration
	dialTimeout time.Duration
	retryMin    time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	// wg counts the call loops and the connections.
	wg sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	entries  map[reverseKey]*reverseEntry
	conns    map[*reverseConn]struct{}
	refused  int       // connections over the limit since the last warning
	lastWarn time.Time // the time of the last warning about the limit
}

// reverseEntry is one mapping of a Reverser.
type reverseEntry struct {
	m ReverseMapping
	// retryLog limits the warnings about calls that fail.
	retryLog time.Time
}

// reverseConn is one open guest connection or flow.
type reverseConn struct {
	st   net.Conn
	once sync.Once
}

// abort closes the stream before the end of the forward frames, so that
// the guest sees an abort and resets the guest connection.
func (c *reverseConn) abort() { c.once.Do(func() { closeStream(c.st) }) }

// closeStream closes a guest stream. A yamux stream that this side closed
// still gives the data of the peer to Read, so the deadline stops a Read
// that waits.
func closeStream(st net.Conn) {
	_ = st.SetReadDeadline(time.Now())
	_ = st.Close()
}

// NewReverser returns a Reverser that opens calls with d. d must not be
// nil.
func NewReverser(d ReverseDialer, opts ReverseOptions) *Reverser {
	if d == nil {
		panic("portfwd: NewReverser needs a ReverseDialer")
	}
	r := &Reverser{
		dialer:      d,
		check:       opts.Check,
		done:        opts.Done,
		dial:        opts.Dial,
		log:         opts.Logger,
		maxConns:    MaxReverseConns,
		idle:        ReverseIdle,
		dialTimeout: ReverseDialTimeout,
		retryMin:    50 * time.Millisecond,
		entries:     make(map[reverseKey]*reverseEntry),
		conns:       make(map[*reverseConn]struct{}),
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	if r.dial == nil {
		var d net.Dialer
		r.dial = d.DialContext
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	return r
}

// Open validates m (see ReverseMapping.Validate) and opens its first call.
// It returns when the guest listens on the guest port, or with the error
// of the guest, for example when another guest program uses the port.
// Then the Reverser keeps a call open for the port until CloseAll.
//
// The same mapping again does nothing. Another mapping on the same guest
// port and protocol gives an error that wraps ErrConflict, as does a
// mapping over MaxReverseMappings. After CloseAll, Open returns ErrClosed.
func (r *Reverser) Open(ctx context.Context, m ReverseMapping) error {
	m, err := m.Validate()
	if err != nil {
		return err
	}
	r.mu.Lock()
	switch old := r.entries[m.key()]; {
	case r.closed:
		r.mu.Unlock()
		return ErrClosed
	case old != nil && old.m == m:
		r.mu.Unlock()
		return nil
	case old != nil:
		r.mu.Unlock()
		return errConflict("Remove one of the two host ports.",
			"the guest port %d/%s already reaches host port %d", m.GuestPort, m.Proto, old.m.HostPort)
	case len(r.entries) >= MaxReverseMappings:
		r.mu.Unlock()
		return errConflict("Use fewer host ports.", "the sandbox already has %d host ports, the maximum", MaxReverseMappings)
	}
	e := &reverseEntry{m: m}
	r.entries[m.key()] = e
	r.mu.Unlock()

	st, err := r.listen(ctx, e)
	if err != nil {
		r.mu.Lock()
		if r.entries[m.key()] == e {
			delete(r.entries, m.key())
		}
		r.mu.Unlock()
		return err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		closeStream(st)
		return ErrClosed
	}
	r.wg.Add(1)
	r.mu.Unlock()
	go r.loop(e, st)
	return nil
}

// listen opens one call for e. It stops when ctx or the Reverser ends.
func (r *Reverser) listen(ctx context.Context, e *reverseEntry) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	st, err := r.dialer.ListenReverse(ctx, guestproto.PortReverse{Proto: e.m.Proto, GuestPort: e.m.GuestPort})
	if err != nil {
		if r.ctx.Err() != nil {
			return nil, ErrClosed
		}
		return nil, fmt.Errorf("the guest cannot listen on port %d/%s: %s", e.m.GuestPort, e.m.Proto, cleanText(err.Error(), 256))
	}
	return st, nil
}

// Mappings returns the mappings, sorted by protocol and guest port.
func (r *Reverser) Mappings() []ReverseMapping {
	r.mu.Lock()
	out := make([]ReverseMapping, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, e.m)
	}
	r.mu.Unlock()
	slices.SortFunc(out, func(a, b ReverseMapping) int {
		if a.Proto != b.Proto {
			if a.Proto < b.Proto {
				return -1
			}
			return 1
		}
		return int(a.GuestPort) - int(b.GuestPort)
	})
	return out
}

// Active returns the number of open connections and flows.
func (r *Reverser) Active() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.conns)
}

// CloseAll ends the calls and aborts the open connections. After
// CloseAll, Open returns ErrClosed. CloseAll returns when all goroutines
// of the Reverser have ended. A second call does nothing.
func (r *Reverser) CloseAll() {
	r.mu.Lock()
	r.closed = true
	r.entries = make(map[reverseKey]*reverseEntry)
	conns := make([]*reverseConn, 0, len(r.conns))
	for c := range r.conns {
		conns = append(conns, c)
	}
	r.mu.Unlock()
	r.cancel()
	for _, c := range conns {
		c.abort()
	}
	r.wg.Wait()
}

// loop waits for the guest connections of e on st, one call at a time,
// until the Reverser closes. After an error it opens the call again, with
// a longer wait after each error.
func (r *Reverser) loop(e *reverseEntry, st net.Conn) {
	defer r.wg.Done()
	var delay time.Duration
	for {
		if st == nil {
			if !r.sleep(delay) {
				return
			}
			var err error
			st, err = r.listen(r.ctx, e)
			if err != nil {
				if r.ctx.Err() != nil {
					return
				}
				r.retryWarn(e, err)
				delay = r.nextDelay(delay)
				continue
			}
		}
		var resp guestproto.Response
		cur := st
		stop := context.AfterFunc(r.ctx, func() { closeStream(cur) })
		err := guestproto.ReadJSON(st, &resp)
		if !stop() || r.ctx.Err() != nil {
			closeStream(st)
			return
		}
		if err != nil || !resp.OK {
			closeStream(st)
			st = nil
			if err == nil {
				err = errors.New(resp.Error)
			}
			r.retryWarn(e, err)
			delay = r.nextDelay(delay)
			continue
		}
		delay = 0
		r.handle(e, st)
		st = nil
	}
}

// nextDelay returns the wait before the next call after an error.
func (r *Reverser) nextDelay(d time.Duration) time.Duration {
	return min(max(2*d, r.retryMin), reverseRetryMax)
}

// sleep waits for d. It returns false when the Reverser closes.
func (r *Reverser) sleep(d time.Duration) bool {
	if d <= 0 {
		return r.ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.ctx.Done():
		return false
	}
}

// retryWarn writes a warning about a failed call of e, at most one time
// in warnEvery for each mapping.
func (r *Reverser) retryWarn(e *reverseEntry, err error) {
	r.mu.Lock()
	warn := time.Since(e.retryLog) >= warnEvery
	if warn {
		e.retryLog = time.Now()
	}
	r.mu.Unlock()
	if warn {
		r.log.Warn("host port: the guest call failed; trying again", "guest_port", e.m.GuestPort, "proto", e.m.Proto,
			"error", cleanText(err.Error(), 256))
	}
}

// handle starts the forward of one guest connection, or aborts it when
// the limit is full or the Reverser is closed.
func (r *Reverser) handle(e *reverseEntry, st net.Conn) {
	c := &reverseConn{st: st}
	r.mu.Lock()
	switch {
	case r.closed:
		r.mu.Unlock()
		c.abort()
		return
	case len(r.conns) >= r.maxConns:
		r.refused++
		warn := time.Since(r.lastWarn) >= warnEvery
		refused := r.refused
		if warn {
			r.lastWarn = time.Now()
			r.refused = 0
		}
		r.mu.Unlock()
		if warn {
			r.log.Warn("host port connection refused: the sandbox has too many open connections",
				"guest_port", e.m.GuestPort, "limit", r.maxConns, "refused", refused)
		}
		c.abort()
		r.finish(ReverseResult{Mapping: e.m, Start: time.Now(),
			Failed: fmt.Sprintf("the sandbox has %d open host port connections, the maximum", r.maxConns)})
		return
	}
	r.conns[c] = struct{}{}
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			delete(r.conns, c)
			r.mu.Unlock()
		}()
		res := ReverseResult{Mapping: e.m, Start: time.Now()}
		if e.m.Proto == guestproto.ReverseUDP {
			r.serveUDP(c, &res)
		} else {
			r.serveTCP(c, &res)
		}
		r.finish(res)
	}()
}

// finish sets the duration of res, writes the debug line and calls Done.
func (r *Reverser) finish(res ReverseResult) {
	res.Duration = time.Since(res.Start)
	end := res.End
	switch {
	case res.Denied != nil:
		end = "denied: " + res.Denied.Error()
	case res.Failed != "":
		end = "failed: " + res.Failed
	}
	host := ""
	if res.Addr.IsValid() {
		host = res.Addr.String()
	}
	r.log.Debug("host port connection", "proto", res.Mapping.Proto, "guest_port", res.Mapping.GuestPort,
		"host", host, "bytes_to_host", res.BytesToHost, "bytes_to_guest", res.BytesToGuest,
		"duration", res.Duration.Round(time.Millisecond), "end", cleanText(end, 256))
	if r.done != nil {
		r.done(res)
	}
}

// connect checks and connects to the host addresses of m in sequence. A
// TCP connect tries the next address only when the address refuses the
// connection or the host does not have it.
func (r *Reverser) connect(m ReverseMapping, res *ReverseResult) net.Conn {
	ctx, cancel := context.WithTimeout(r.ctx, r.dialTimeout)
	defer cancel()
	for _, addr := range m.hostAddrs() {
		res.Addr = addr
		if r.check != nil {
			if err := r.check(m, addr); err != nil {
				res.Denied = err
				return nil
			}
		}
		network := "tcp"
		if m.Proto == guestproto.ReverseUDP {
			network = "udp"
		}
		if addr.Addr().Is4() {
			network += "4"
		} else {
			network += "6"
		}
		c, err := r.dial(ctx, network, addr.String())
		if err == nil {
			res.Failed = ""
			return c
		}
		res.Failed = hostDialError(ctx, addr, err)
		if !neterr.Is(err, syscall.ECONNREFUSED, syscall.EADDRNOTAVAIL, syscall.EAFNOSUPPORT, syscall.ENETUNREACH) {
			return nil
		}
	}
	return nil
}

// hostDialError returns the reason of a failed connect to addr. It has
// only fixed text, the address and the errno text.
func hostDialError(ctx context.Context, addr netip.AddrPort, err error) string {
	var errno syscall.Errno
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Sprintf("no answer from %s", addr)
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		return "the sandbox stopped"
	case neterr.Is(err, syscall.ECONNREFUSED):
		return fmt.Sprintf("nothing listens on %s", addr)
	case errors.As(err, &errno):
		return fmt.Sprintf("cannot connect to %s: %s", addr, errno.Error())
	}
	return fmt.Sprintf("cannot connect to %s", addr)
}

// serveTCP carries one guest TCP connection to the host service.
func (r *Reverser) serveTCP(c *reverseConn, res *ReverseResult) {
	hc := r.connect(res.Mapping, res)
	if hc == nil {
		c.abort()
		return
	}
	fc := guestproto.NewForwardConn(c.st)
	var cause atomic.Pointer[string]
	abort := func(why string) {
		if r.ctx.Err() != nil {
			why = "the sandbox stopped"
		}
		cause.CompareAndSwap(nil, &why)
		reset(hc)
		_ = fc.Close()
	}
	stop := context.AfterFunc(r.ctx, func() { abort("the sandbox stopped") })
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		n, err := io.Copy(hc, fc)
		res.BytesToHost = n
		if err == nil {
			// The guest program closed its write side.
			err = closeWrite(hc)
		}
		if err != nil {
			abort("guest to host: " + err.Error())
		}
	}()
	n, err := io.Copy(fc, hc)
	res.BytesToGuest = n
	if err == nil {
		// The host service closed its write side.
		err = fc.CloseWrite()
	}
	if err != nil {
		abort("host to guest: " + err.Error())
	}
	<-done
	_ = fc.Close()
	_ = hc.Close()
	res.End = "closed"
	if p := cause.Load(); p != nil {
		res.End = *p
	}
}

// serveUDP carries one guest UDP flow to the host service. A flow ends
// when the guest ends it, when the stream fails, or after r.idle with no
// datagram. A datagram that is too large for the host is lost, and the flow
// goes on.
func (r *Reverser) serveUDP(c *reverseConn, res *ReverseResult) {
	hc := r.connect(res.Mapping, res)
	if hc == nil {
		c.abort()
		return
	}
	growUDPBuffer(hc)
	var (
		wmu      sync.Mutex // serialises the writes to the stream
		last     atomic.Int64
		toHost   atomic.Int64
		toGuest  atomic.Int64
		endOnce  sync.Once
		endCause string
	)
	last.Store(time.Now().UnixNano())
	end := func(why string, sendEnd bool) {
		endOnce.Do(func() {
			endCause = why
			if r.ctx.Err() != nil {
				endCause = "the sandbox stopped"
			}
			_ = hc.Close()
			if sendEnd {
				// The deadline also stops a write of the other
				// direction that waits for the guest.
				_ = c.st.SetWriteDeadline(time.Now().Add(time.Second))
				wmu.Lock()
				_ = WriteDatagramEnd(c.st)
				wmu.Unlock()
			}
			c.abort()
		})
	}
	stop := context.AfterFunc(r.ctx, func() { end("the sandbox stopped", false) })
	defer stop()

	// The host to guest direction.
	hostDone := make(chan struct{})
	go func() {
		defer close(hostDone)
		buf := make([]byte, guestproto.MaxReverseFrame)
		for {
			n, err := hc.Read(buf)
			if err != nil {
				if neterr.Is(err, syscall.ECONNREFUSED) {
					// No service listens yet. A later datagram can
					// reach it.
					continue
				}
				if errors.Is(err, net.ErrClosed) {
					return
				}
				end("host read: "+err.Error(), true)
				return
			}
			wmu.Lock()
			err = WriteDatagram(c.st, buf[:n])
			wmu.Unlock()
			if err != nil {
				end("host to guest: "+err.Error(), false)
				return
			}
			toGuest.Add(int64(n))
			last.Store(time.Now().UnixNano())
		}
	}()

	// The idle timer.
	idleDone := make(chan struct{})
	quit := make(chan struct{})
	go func() {
		defer close(idleDone)
		t := time.NewTicker(max(r.idle/4, time.Millisecond))
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
				if time.Since(time.Unix(0, last.Load())) >= r.idle {
					end("idle", true)
					return
				}
			}
		}
	}()

	// The guest to host direction.
	buf := make([]byte, guestproto.MaxReverseFrame)
	for {
		d, err := ReadDatagram(c.st, buf)
		if err != nil {
			if errors.Is(err, io.EOF) {
				end("closed", false)
			} else {
				end("guest to host: "+err.Error(), false)
			}
			break
		}
		last.Store(time.Now().UnixNano())
		_, err = hc.Write(d)
		if neterr.Is(err, syscall.EMSGSIZE) {
			continue
		}
		if err != nil && !neterr.Is(err, syscall.ECONNREFUSED) {
			if errors.Is(err, net.ErrClosed) {
				break
			}
			end("guest to host: "+err.Error(), true)
			break
		}
		toHost.Add(int64(len(d)))
	}
	// When another goroutine ended the flow, this waits until it is done.
	end("closed", false)
	close(quit)
	<-hostDone
	<-idleDone
	res.BytesToHost, res.BytesToGuest = toHost.Load(), toGuest.Load()
	res.End = endCause
}
