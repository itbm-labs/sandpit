package gateway

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

// The connections of the tests that have no real network, for synctest.

// halfPipe is one end of an in-memory connection with a half-close.
type halfPipe struct {
	net.Conn // reads
	w        net.Conn
}

func newHalfPipe() (a, b net.Conn) {
	r1, w1 := net.Pipe()
	r2, w2 := net.Pipe()
	return halfPipe{r1, w2}, halfPipe{r2, w1}
}

func (c halfPipe) Write(b []byte) (int, error)        { return c.w.Write(b) }
func (c halfPipe) CloseWrite() error                  { return c.w.Close() }
func (c halfPipe) Close() error                       { return errors.Join(c.w.Close(), c.Conn.Close()) }
func (c halfPipe) SetWriteDeadline(t time.Time) error { return c.w.SetWriteDeadline(t) }
func (c halfPipe) SetDeadline(t time.Time) error {
	return errors.Join(c.w.SetWriteDeadline(t), c.SetReadDeadline(t))
}

// pipeListener is a listener for in-memory connections.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return gatewayAddr{} }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	c1, c2 := newHalfPipe()
	select {
	case l.conns <- c2:
		return c1, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// inMemory makes a harness with no real network: ln gets each connection to
// an upstream.
func inMemory(ln *pipeListener) harnessOpt {
	return func(h *harness, o *Options) {
		h.inMemory = true
		o.Dial = ln.dial
	}
}
