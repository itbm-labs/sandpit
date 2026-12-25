// Package wsstream carries the bytes of one TCP connection over a WebSocket,
// with a half close in each direction. The daemon and the client library use
// it for the connections to a port of a sandbox
// (GET /v1/sandboxes/{id}/guest-ports/{port}/connect).
//
// Each binary message has bytes of the connection. An empty binary message
// tells that the sender sends no more bytes, as a TCP FIN does. When both
// sides sent it, the WebSocket closes with the status 1000. Each other end is
// an abort, as a TCP reset. A text message is an error: the receiver closes
// the WebSocket with the status 1003.
package wsstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	// MaxMessage is the largest message that a Conn accepts.
	MaxMessage = 1 << 20
	// maxWrite is the largest message that a Conn sends.
	maxWrite = 256 << 10
)

// ErrAborted tells that the connection ended before both sides sent the end
// of their data. The errors of Read and Write wrap it.
var ErrAborted = errors.New("the connection was aborted")

// Conn is one end of the connection. It implements net.Conn. Read, Write and
// Close are safe for use at the same time.
type Conn struct {
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	rmu sync.Mutex
	r   io.Reader // the message that Read reads, or nil
	got bool      // the message has bytes

	wmu sync.Mutex

	// readEnd and writeEnd tell that the peer and this side sent the end of
	// the data.
	readEnd, writeEnd atomic.Bool
	gone              chan struct{}
	closeOnce         sync.Once
	readDL, writeDL   deadline
}

// New starts a connection on ws and owns it. The end of ctx aborts the
// connection.
func New(ctx context.Context, ws *websocket.Conn) *Conn {
	ws.SetReadLimit(MaxMessage)
	c := &Conn{ws: ws, gone: make(chan struct{})}
	c.ctx, c.cancel = context.WithCancel(ctx)
	c.readDL.cancel, c.writeDL.cancel = c.cancel, c.cancel
	return c
}

// Read gives the bytes of the peer. It returns io.EOF after the peer sent the
// end of its data.
func (c *Conn) Read(p []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	if c.readEnd.Load() {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if c.r == nil {
			typ, r, err := c.ws.Reader(c.ctx)
			if err != nil {
				return 0, c.fail(&c.readDL, err)
			}
			if typ != websocket.MessageBinary {
				_ = c.ws.Close(websocket.StatusUnsupportedData, "only binary messages")
				return 0, fmt.Errorf("%w: the peer sent a text message", ErrAborted)
			}
			c.r, c.got = r, false
		}
		n, err := c.r.Read(p)
		c.got = c.got || n > 0
		switch {
		case errors.Is(err, io.EOF):
			c.r = nil
			if !c.got {
				c.end()
				return 0, io.EOF
			}
		case err != nil && n == 0:
			return 0, c.fail(&c.readDL, err)
		}
		if n > 0 {
			return n, nil
		}
	}
}

// end notes the end of the data of the peer. The WebSocket needs a reader for
// its control frames also after it, and only a read shows that the peer is
// gone.
func (c *Conn) end() {
	c.readEnd.Store(true)
	closed := c.ws.CloseRead(c.ctx)
	context.AfterFunc(closed, func() { close(c.gone) })
}

// Gone returns a channel that closes when the WebSocket ends after the end of
// the data of the peer. Before that, Read shows the end of the WebSocket.
func (c *Conn) Gone() <-chan struct{} { return c.gone }

// Ended tells if both sides sent the end of their data.
func (c *Conn) Ended() bool { return c.readEnd.Load() && c.writeEnd.Load() }

// Write sends p.
func (c *Conn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.writeEnd.Load() {
		return 0, errors.New("write after CloseWrite")
	}
	n := 0
	for n < len(p) {
		m := p[n:min(len(p), n+maxWrite)]
		if err := c.ws.Write(c.ctx, websocket.MessageBinary, m); err != nil {
			return n, c.fail(&c.writeDL, err)
		}
		n += len(m)
	}
	return n, nil
}

// CloseWrite tells the peer that this side sends no more bytes.
func (c *Conn) CloseWrite() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.writeEnd.Load() {
		return nil
	}
	c.writeEnd.Store(true)
	if err := c.ws.Write(c.ctx, websocket.MessageBinary, nil); err != nil {
		return c.fail(&c.writeDL, err)
	}
	return nil
}

// Close ends the connection. Before both sides sent the end of their data, it
// aborts the connection.
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		if c.Ended() {
			_ = c.ws.Close(websocket.StatusNormalClosure, "")
		}
		_ = c.ws.CloseNow()
		c.cancel()
	})
	return nil
}

// Abort closes the WebSocket with a status and a reason of at most 123 bytes,
// which the error of the peer shows.
func (c *Conn) Abort(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		_ = c.ws.Close(code, reason)
		_ = c.ws.CloseNow()
		c.cancel()
	})
}

// fail returns the error of a read or a write.
func (c *Conn) fail(d *deadline, err error) error {
	if d.passed.Load() {
		return os.ErrDeadlineExceeded
	}
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		if ce.Reason != "" {
			return fmt.Errorf("%w: %q", ErrAborted, ce.Reason)
		}
		return fmt.Errorf("%w: close status %d", ErrAborted, int(ce.Code))
	}
	return fmt.Errorf("%w: %w", ErrAborted, err)
}

// deadline ends the connection at a time. As with the net.Conn of the
// WebSocket library, the connection is not usable after a deadline.
type deadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	passed atomic.Bool
	cancel context.CancelFunc
}

func (d *deadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	if t.IsZero() {
		return
	}
	d.timer = time.AfterFunc(time.Until(t), func() {
		d.passed.Store(true)
		d.cancel()
	})
}

// SetDeadline implements net.Conn. After a deadline, the connection is not
// usable.
func (c *Conn) SetDeadline(t time.Time) error {
	c.readDL.set(t)
	c.writeDL.set(t)
	return nil
}

// SetReadDeadline implements net.Conn. See SetDeadline.
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.readDL.set(t)
	return nil
}

// SetWriteDeadline implements net.Conn. See SetDeadline.
func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.writeDL.set(t)
	return nil
}

// LocalAddr implements net.Conn.
func (c *Conn) LocalAddr() net.Addr { return addr{} }

// RemoteAddr implements net.Conn.
func (c *Conn) RemoteAddr() net.Addr { return addr{} }

type addr struct{}

func (addr) Network() string { return "websocket" }
func (addr) String() string  { return "websocket" }
