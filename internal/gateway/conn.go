package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
)

// closeWrite ends the write side of c. A yamux stream has no CloseWrite,
// but its Close only ends the write side: the stream can still read. A
// connection with no half-close is closed.
func closeWrite(c net.Conn) error {
	switch x := c.(type) {
	case interface{ CloseWrite() error }:
		return x.CloseWrite()
	case *yamux.Stream:
		return x.Close()
	default:
		return c.Close()
	}
}

// guestConn wraps a stream from the helper. A yamux deadline error is not
// "temporary", and crypto/tls then treats a read deadline as a fatal error
// of the connection. guestConn returns os.ErrDeadlineExceeded instead, as a
// net.Conn of the standard library does.
type guestConn struct{ net.Conn }

func (c *guestConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	return n, mapTimeout(err)
}

func (c *guestConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	return n, mapTimeout(err)
}

func (c *guestConn) CloseWrite() error { return closeWrite(c.Conn) }

func mapTimeout(err error) error {
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		return err
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return os.ErrDeadlineExceeded
	}
	return err
}

// peekedConn reads from a buffered reader first. The gateway uses it after
// it peeks at the first bytes of a connection. When the buffer is empty, it
// reads from src, the reader under the buffer, so that the large peek
// buffer can be freed.
type peekedConn struct {
	net.Conn
	r   *bufio.Reader
	src io.Reader
}

// newPeekedConn returns a connection that reads from r, then from src. src
// is the reader that r reads from.
func newPeekedConn(c net.Conn, r *bufio.Reader, src io.Reader) *peekedConn {
	return &peekedConn{Conn: c, r: r, src: src}
}

func (c *peekedConn) Read(p []byte) (int, error) {
	if c.r != nil {
		if c.r.Buffered() > 0 {
			return c.r.Read(p)
		}
		c.r = nil
	}
	return c.src.Read(p)
}

func (c *peekedConn) CloseWrite() error { return closeWrite(c.Conn) }

// budgetConn is an upstream connection that counts against the upstream
// connection limit of its sandbox. Close gives the place back.
type budgetConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *budgetConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

func (c *budgetConn) CloseWrite() error { return closeWrite(c.Conn) }

// countConn counts the bytes in each direction.
type countConn struct {
	net.Conn
	read, written atomic.Int64
}

func (c *countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func (c *countConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.written.Add(int64(n))
	return n, err
}

func (c *countConn) CloseWrite() error { return closeWrite(c.Conn) }

// trafficConn adds the bytes of a stream of the guest to the counters of
// its sandbox.
type trafficConn struct {
	net.Conn
	t *Traffic
}

func (c *trafficConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.t.Add(0, int64(n))
	return n, err
}

func (c *trafficConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.t.Add(int64(n), 0)
	return n, err
}

func (c *trafficConn) CloseWrite() error { return closeWrite(c.Conn) }

// trackedConn closes done when the connection closes. It also records the
// end of the stream from the guest (see halfClosed), and a guest that takes
// no data (see stalled).
type trackedConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
	eof  atomic.Bool
	// stalled tells that the last write waited until its deadline. An HTTP/2
	// server then closes the connection, with all its streams.
	stalled atomic.Bool
}

func (c *trackedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if errors.Is(err, io.EOF) {
		c.eof.Store(true)
	}
	return n, err
}

func (c *trackedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.stalled.Store(errors.Is(err, os.ErrDeadlineExceeded))
	return n, err
}

// halfClosed tells if the guest closed its side of the connection. A guest
// can close only its write side and still wait for the response: BusyBox
// wget does this for https URLs through the proxy.
func (c *trackedConn) halfClosed() bool { return c.eof.Load() }

func newTrackedConn(c net.Conn) *trackedConn {
	return &trackedConn{Conn: c, done: make(chan struct{})}
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.done) })
	return err
}

func (c *trackedConn) CloseWrite() error { return closeWrite(c.Conn) }

// oneConnListener gives one connection to an http.Server. Its second
// Accept waits until that connection closes, so that Serve returns when
// the connection ends.
type oneConnListener struct {
	mu     sync.Mutex
	c      net.Conn
	done   <-chan struct{}
	closed chan struct{}
	once   sync.Once
}

func newOneConnListener(c net.Conn, done <-chan struct{}) *oneConnListener {
	return &oneConnListener{c: c, done: done, closed: make(chan struct{})}
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	c := l.c
	l.c = nil
	l.mu.Unlock()
	if c != nil {
		return c, nil
	}
	select {
	case <-l.done:
	case <-l.closed:
	}
	return nil, net.ErrClosed
}

func (l *oneConnListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *oneConnListener) Addr() net.Addr { return gatewayAddr{} }

type gatewayAddr struct{}

func (gatewayAddr) Network() string { return "sandpit" }
func (gatewayAddr) String() string  { return "gateway" }

// splice copies bytes both ways between the guest and the upstream. The
// end of data in one direction ends only that direction (half-close). An
// error, the end of ctx, or no data in either direction for idle, ends
// both. When the guest has ended its side, one write to the guest that
// waits for guestWriteStall also ends both: a half-closed guest that takes
// no data, or a guest connection that the helper closed. n counts the bytes
// sent from the guest to the upstream and the bytes received.
func splice(ctx context.Context, guest, up net.Conn, idle time.Duration, n *byteCount) {
	s := &spliceState{}
	s.last.Store(time.Now().UnixNano())
	s.abortFn = func() {
		s.aborted.Store(true)
		now := time.Now()
		_ = guest.SetDeadline(now)
		_ = up.SetDeadline(now)
		_ = guest.Close()
		_ = up.Close()
	}
	stop := context.AfterFunc(ctx, s.abort)
	defer stop()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.copy(up, guest, idle, nil, &n.sent)
		s.guestEnded.Store(true)
		_ = guest.SetWriteDeadline(time.Now().Add(min(idle, guestWriteStall)))
	}()
	go func() {
		defer wg.Done()
		s.copy(guest, up, idle, &s.guestEnded, &n.received)
	}()
	wg.Wait()
	_ = guest.Close()
	_ = up.Close()
}

type spliceState struct {
	// last is the time of the last data in either direction.
	last    atomic.Int64
	aborted atomic.Bool
	// guestEnded tells that the copy from the guest has ended.
	guestEnded atomic.Bool
	once       sync.Once
	abortFn    func()
}

func (s *spliceState) abort() { s.once.Do(s.abortFn) }

// copy copies from src to dst until the end of src. A read that waits for
// idle with no data in either direction ends the copy with abort. A write
// waits at most idle, or guestWriteStall once stall is set. total counts the
// bytes that dst took.
func (s *spliceState) copy(dst, src net.Conn, idle time.Duration, stall *atomic.Bool, total *atomic.Int64) {
	buf := make([]byte, 32<<10)
	writeLimit := func() time.Duration {
		if stall != nil && stall.Load() {
			return min(idle, guestWriteStall)
		}
		return idle
	}
	for {
		_ = src.SetReadDeadline(time.Now().Add(idle))
		n, err := src.Read(buf)
		if n > 0 {
			s.last.Store(time.Now().UnixNano())
			limit := writeLimit()
			_ = dst.SetWriteDeadline(time.Now().Add(limit))
			if limit == idle && writeLimit() != idle {
				// stall was set at the same time.
				_ = dst.SetWriteDeadline(time.Now().Add(writeLimit()))
			}
			w, werr := dst.Write(buf[:n])
			total.Add(int64(w))
			if werr != nil {
				s.abort()
				return
			}
		}
		if err == nil {
			continue
		}
		if s.aborted.Load() {
			return
		}
		if isTimeout(err) && time.Since(time.Unix(0, s.last.Load())) < idle {
			continue // The other direction has data.
		}
		if errors.Is(err, io.EOF) {
			if closeWrite(dst) != nil {
				s.abort()
			}
			return
		}
		s.abort()
		return
	}
}

func isTimeout(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, yamux.ErrTimeout) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
