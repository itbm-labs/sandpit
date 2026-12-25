//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Port forwarding.
//
// The daemon sends one guestproto.OpPortForward call for each connection to
// a published host port. Request.GuestPort gives the TCP port in the guest.
// The guest agent connects to that port on 127.0.0.1. When 127.0.0.1
// refuses the connection or is not available, the guest agent tries [::1].
// Thus a server that listens only on [::1] also works. Many development
// servers do this, because the guest /etc/hosts can map localhost to ::1.
// The guest agent connects to no other address, and it does not resolve
// names. Thus the guest and the request cannot select the address. When
// dockerd is about to start a container that publishes the port, the guest
// agent waits for it (dialGuestPort in dockerrestart.go).
//
// When the connection is open, the guest agent answers OK. Then it carries
// the bytes in both directions with a guestproto.ForwardConn. The end of
// the data in one direction is a half-close: a TCP CloseWrite in the guest,
// and a FrameFwdCloseWrite frame on the stream. An abort of the stream
// resets the guest connection. A reset or an error of the guest connection
// aborts the stream. A shutdown of the guest agent aborts all forwards.
//
// The daemon sets the real limits for each sandbox. The guest agent has its
// own limit of maxPortForwards open forwards. Thus a fault in the daemon
// cannot use all the file descriptors of the guest.

const (
	// portForwardLimit is the default of maxPortForwards.
	portForwardLimit = 1024
	// portDialTimeout limits the time to connect to the guest port. It
	// includes the second try on [::1].
	portDialTimeout = 5 * time.Second
	// portKeepAlive is the TCP keepalive period of a guest connection.
	portKeepAlive = 30 * time.Second
)

// maxPortForwards is the largest number of open port forwards of one guest
// agent. A call over the limit gets an error. The count includes the calls
// that connect. Tests change the value before the guest starts.
var maxPortForwards = portForwardLimit

// The loopback addresses of the guest, in the order of the tries.
var (
	loopback4 = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	loopback6 = netip.IPv6Loopback()
)

func init() { registerFeature(guestproto.FeaturePortForward) }

// portForwarders holds the port forward state of each running agent. The
// agent struct is in main.go, and each optional feature keeps its state in
// its own file. Tests run more than one agent in a process.
var portForwarders = struct {
	mu sync.Mutex
	m  map[*agent]*portForwarder
}{m: make(map[*agent]*portForwarder)}

// portForwarder is the port forward state of one agent.
type portForwarder struct {
	// ctx is cancelled when the agent quits. Then the connects that wait
	// stop, and the open forwards abort.
	ctx context.Context
	max int
	// limitLog limits the log lines about refused calls.
	limitLog rateLog

	mu   sync.Mutex
	open int
}

// portForwarder returns the port forward state of the agent. It makes the
// state on the first call. When the agent quits, it removes the state.
func (a *agent) portForwarder() *portForwarder {
	portForwarders.mu.Lock()
	defer portForwarders.mu.Unlock()
	if f := portForwarders.m[a]; f != nil {
		return f
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &portForwarder{ctx: ctx, max: maxPortForwards}
	portForwarders.m[a] = f
	go func() {
		<-a.quit
		cancel()
		portForwarders.mu.Lock()
		if portForwarders.m[a] == f {
			delete(portForwarders.m, a)
		}
		portForwarders.mu.Unlock()
	}()
	return f
}

// acquire counts one more open forward. It returns false when the limit
// is reached.
func (f *portForwarder) acquire() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open >= f.max {
		return false
	}
	f.open++
	return true
}

// release counts one less open forward.
func (f *portForwarder) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open--
}

// active returns the number of open forwards.
func (f *portForwarder) active() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

// portForward handles guestproto.OpPortForward. It returns when the
// forward ends.
func (a *agent) portForward(req guestproto.Request, st net.Conn) {
	if req.GuestPort == 0 {
		_ = guestproto.WriteJSON(st, errResp("the guest port is 0; use a port from 1 to 65535"))
		return
	}
	f := a.portForwarder()
	if !f.acquire() {
		f.limitLog.printf(a.log, "port forward: %d forwards are open; refused a new forward", f.max)
		_ = guestproto.WriteJSON(st, errResp("the guest agent has %d open port forwards, which is the limit", f.max))
		return
	}
	defer f.release()

	c, err := a.dialGuestPort(f.ctx, req.GuestPort)
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	tc, ok := c.(*net.TCPConn)
	if !ok {
		// dialTCP gives only TCP connections.
		_ = c.Close()
		_ = guestproto.WriteJSON(st, errResp("connect to port %d in the guest: not a TCP connection", req.GuestPort))
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		resetTCP(tc)
		return
	}
	sc := &closeNotifyConn{Conn: st, closed: make(chan struct{})}
	spliceForward(f.ctx, a.log, guestproto.NewForwardConn(sc), sc.closed, tc)
}

// closeNotifyConn wraps a stream. Its Close also closes the channel
// closed. A ForwardConn closes its stream at an abort, so spliceForward
// uses the channel to see an abort that Read does not show.
type closeNotifyConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *closeNotifyConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// dialFunc connects to addr on the network ("tcp4" or "tcp6").
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// dialTCP connects with TCP keepalive on. ctx sets the timeout.
func dialTCP(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{KeepAlive: portKeepAlive}
	return d.DialContext(ctx, network, addr)
}

// dialLoopback connects to TCP port on 127.0.0.1. When 127.0.0.1 refuses
// the connection or is not available (ECONNREFUSED or EADDRNOTAVAIL), it
// tries [::1]. The error text has only fixed text, the address and the
// errno text.
func dialLoopback(ctx context.Context, dial dialFunc, port uint16) (net.Conn, error) {
	addr4 := netip.AddrPortFrom(loopback4, port).String()
	c, err4 := dial(ctx, "tcp4", addr4)
	if err4 == nil {
		return c, nil
	}
	if !errors.Is(err4, syscall.ECONNREFUSED) && !errors.Is(err4, syscall.EADDRNOTAVAIL) {
		return nil, dialError(ctx, port, addr4, err4)
	}
	addr6 := netip.AddrPortFrom(loopback6, port).String()
	c, err6 := dial(ctx, "tcp6", addr6)
	if err6 == nil {
		return c, nil
	}
	if errors.Is(err6, syscall.ECONNREFUSED) || noIPv6(err6) {
		// The error of [::1] adds no information. Report the error of
		// 127.0.0.1.
		if errors.Is(err4, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("connect to port %d in the guest: nothing listens on %s or %s", port, loopback4, loopback6)
		}
		return nil, dialError(ctx, port, addr4, err4)
	}
	return nil, dialError(ctx, port, addr6, err6)
}

// noIPv6 tells if err shows that the guest cannot use the IPv6 loopback
// address, for example because its kernel has no IPv6.
func noIPv6(err error) bool {
	return errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) ||
		errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EPROTONOSUPPORT)
}

// dialError returns the error of a failed connect to addr.
func dialError(ctx context.Context, port uint16, addr string, err error) error {
	var errno syscall.Errno
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("connect to port %d in the guest: no answer in %v", port, portDialTimeout)
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		return errors.New("the guest is shutting down")
	case errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("connect to port %d in the guest: nothing listens on %s", port, addr)
	case errors.As(err, &errno):
		return fmt.Errorf("connect to %s in the guest: %s", addr, errno.Error())
	default:
		return fmt.Errorf("connect to %s in the guest: the connection failed", addr)
	}
}

// spliceForward carries bytes between the stream fc and the guest
// connection c until both directions end, or until ctx is cancelled. Then
// it closes both.
//
// The end of the data in one direction closes the write side of the other
// end: io.EOF from fc gives a TCP CloseWrite on c, and EOF from c gives
// fc.CloseWrite. Each other error is an abort: spliceForward closes fc
// before both sides send FrameFwdCloseWrite, so that the peer sees an
// abort. It also resets c, so that the guest server gets ECONNRESET.
//
// stClosed is closed when the stream of fc closes.
func spliceForward(ctx context.Context, lg *logger, fc *guestproto.ForwardConn, stClosed <-chan struct{}, c *net.TCPConn) {
	var aborted atomic.Bool
	abort := sync.OnceFunc(func() {
		aborted.Store(true)
		_ = fc.Close()
		resetTCP(c)
	})
	stop := context.AfterFunc(ctx, abort)
	defer stop()

	// After the FrameFwdCloseWrite frame of the daemon, Read of fc does not
	// show an abort of the daemon. Only Write shows it. Thus, when the guest
	// server sends no more data, the forward would not see the abort, and
	// the guest connection would stay open. fc closes its stream at an
	// abort, so the close of the stream starts a check. A Write with no
	// data sends nothing and gives the error of an abort.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-stClosed:
			if _, err := fc.Write(nil); errors.Is(err, guestproto.ErrForwardAborted) {
				abort()
			}
		case <-done:
		}
	}()

	// half carries one direction: it copies the data, then it closes the
	// write side of dst. An error or a panic aborts the forward.
	half := func(dst io.Writer, src io.Reader, closeWrite func() error) {
		ok := false
		defer func() {
			if !ok {
				abort()
			}
		}()
		defer recoverLog(lg, "port forward")
		if _, err := io.Copy(dst, src); err == nil {
			ok = closeWrite() == nil
		}
	}
	toGuest := make(chan struct{})
	go func() {
		defer close(toGuest)
		// This reads fc until io.EOF or an error, also while the other
		// direction writes to fc.
		half(c, fc, c.CloseWrite)
	}()
	half(fc, c, fc.CloseWrite)
	<-toGuest

	if !aborted.Load() {
		// Both sides sent FrameFwdCloseWrite, so Close ends the stream
		// correctly.
		_ = fc.Close()
		_ = c.Close()
	}
}

// resetTCP closes c with SO_LINGER 0, so that the peer gets a reset.
func resetTCP(c *net.TCPConn) {
	_ = c.SetLinger(0)
	_ = c.Close()
}
