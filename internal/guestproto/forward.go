package guestproto

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// ClientConfig changes the yamux session of a Client.
type ClientConfig struct {
	// MaxStreamWindow is the largest receive window of each stream, in
	// bytes. The guest can send this quantity of data on a stream before
	// the daemon reads it, so the value limits the memory of each stream.
	// Zero selects the default of 1 MiB. A value that is not zero must be
	// 256 KiB or more. The session for port forwarding uses 256 KiB.
	MaxStreamWindow uint32
}

// NewClientWithConfig starts a yamux client on conn with the settings in
// cfg, and checks OpHello. NewClient(conn) is the same as
// NewClientWithConfig(conn, ClientConfig{}). If an error occurs,
// NewClientWithConfig closes conn.
func NewClientWithConfig(conn net.Conn, cfg ClientConfig) (*Client, Response, error) {
	return newClientWithConfig(conn, cfg)
}

// ErrForwardAborted tells that an OpPortForward stream did not end
// correctly. The errors of a ForwardConn wrap it after an abort.
var ErrForwardAborted = errors.New("forward stream aborted")

// errWriteAfterCloseWrite is the error of Write after CloseWrite.
var errWriteAfterCloseWrite = errors.New("forward stream: write after CloseWrite")

// fwdHeader is the length of the frame header of a forward frame: the
// 4-byte length and the type byte.
const fwdHeader = 5

// fwdFrames keeps the buffers that Write uses to make one frame. A buffer
// has space for the header and MaxFwdData bytes of data.
var fwdFrames = sync.Pool{New: func() any {
	b := make([]byte, fwdHeader+MaxFwdData)
	return &b
}}

// ForwardConn is one end of an OpPortForward stream, after the Response
// frame. The daemon and the guest agent both use it.
//
// Write sends the data in FrameFwdData frames. CloseWrite sends one
// FrameFwdCloseWrite frame. It tells the peer that this side sends no more
// data. The yamux stream stays open in both directions, so the peer can
// send data for as long as it must. (Yamux resets a half-closed stream
// after 5 minutes, so ForwardConn does not use the yamux half-close.)
//
// Read gives the data of the peer. It returns io.EOF after the
// FrameFwdCloseWrite frame of the peer.
//
// The stream ends correctly when both sides send FrameFwdCloseWrite and
// then call Close. All other ends are an abort:
//
//   - a side calls Close before both sides sent FrameFwdCloseWrite,
//   - the stream ends with no FrameFwdCloseWrite frame,
//   - a frame has no type, an unknown type, or more than MaxFwdData bytes
//     of data,
//   - a FrameFwdCloseWrite frame has data, or data follows it,
//   - the yamux stream or session fails.
//
// After an abort, Read and Write return an error that wraps
// ErrForwardAborted, and ForwardConn closes the stream. The peer then sees
// the abort too. Read shows an abort of the peer until the
// FrameFwdCloseWrite frame of the peer. After that frame, Write shows it.
// Thus read the ForwardConn until io.EOF or an error.
//
// The data from the peer is untrusted. ForwardConn keeps no copy of it: the
// yamux receive window of the stream limits the memory. Write uses one
// buffer of MaxFwdData bytes from a shared pool for each frame.
//
// A ForwardConn is safe for concurrent use. Close stops a Read or Write
// that waits.
type ForwardConn struct {
	st net.Conn

	// rmu serialises Read. left is the number of data bytes of the current
	// FrameFwdData frame that Read did not give yet.
	rmu  sync.Mutex
	left int

	// wmu serialises Write and CloseWrite, so that the frames of two calls
	// do not mix.
	wmu sync.Mutex

	mu     sync.Mutex
	closed bool  // Close was called
	rdone  bool  // the FrameFwdCloseWrite frame of the peer came
	wdone  bool  // this side sent FrameFwdCloseWrite
	err    error // the cause of an abort; it wraps ErrForwardAborted
}

// NewForwardConn starts the forward frames on st. st is the stream of an
// OpPortForward call after the Response frame. The ForwardConn owns st:
// Close closes it.
func NewForwardConn(st net.Conn) *ForwardConn {
	return &ForwardConn{st: st}
}

// Read reads data of the peer into p.
func (c *ForwardConn) Read(p []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	for {
		if err := c.readErr(); err != nil {
			return 0, err
		}
		if len(p) == 0 {
			return 0, nil
		}
		if c.left > 0 {
			break
		}
		if err := c.readHeader(); err != nil {
			return 0, err
		}
	}
	if len(p) > c.left {
		p = p[:c.left]
	}
	n, err := c.st.Read(p)
	c.left -= n
	if err != nil {
		return n, c.fail(err)
	}
	return n, nil
}

// readHeader reads the header of the next frame. After a FrameFwdData
// frame, c.left is the length of its data, which can be zero. After a
// FrameFwdCloseWrite frame, readHeader returns io.EOF.
func (c *ForwardConn) readHeader() error {
	var hdr [fwdHeader]byte
	if _, err := io.ReadFull(c.st, hdr[:]); err != nil {
		return c.fail(err)
	}
	n := binary.BigEndian.Uint32(hdr[:4])
	if n == 0 {
		return c.abort(errors.New("empty frame"))
	}
	data := n - 1
	switch typ := hdr[4]; typ {
	case FrameFwdData:
		if data > MaxFwdData {
			return c.abort(fmt.Errorf("data frame of %d bytes is larger than %d", data, MaxFwdData))
		}
		c.left = int(data)
		return nil
	case FrameFwdCloseWrite:
		if data != 0 {
			return c.abort(fmt.Errorf("close-write frame with %d bytes of data", data))
		}
		c.mu.Lock()
		c.rdone = true
		closed := c.closed
		c.mu.Unlock()
		if !closed {
			go c.watch()
		}
		return io.EOF
	default:
		return c.abort(fmt.Errorf("frame type %d is not a forward frame", typ))
	}
}

// watch reads the stream after the FrameFwdCloseWrite frame of the peer,
// until the peer closes the stream. Read reads no more frames then, so
// without watch this side would not see an abort of the peer while it
// still writes.
func (c *ForwardConn) watch() {
	var b [1]byte
	var n int
	var err error
	for n == 0 && err == nil {
		n, err = c.st.Read(b[:])
	}
	c.mu.Lock()
	closed, wdone := c.closed, c.wdone
	c.mu.Unlock()
	switch {
	case closed:
	case n > 0:
		c.abort(errors.New("data after the close-write frame"))
	case errors.Is(err, io.EOF) && wdone:
		// Both sides sent FrameFwdCloseWrite, and the peer closed the
		// stream. Close it on this side too.
		_ = c.st.Close()
	case errors.Is(err, io.EOF):
		c.abort(errors.New("the peer closed the stream before this side sent the close-write frame"))
	default:
		c.abort(err)
	}
}

// Write sends p to the peer in FrameFwdData frames.
func (c *ForwardConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.writeErr(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	bp := fwdFrames.Get().(*[]byte)
	defer fwdFrames.Put(bp)
	frame := *bp
	total := 0
	for len(p) > 0 {
		n := min(len(p), MaxFwdData)
		binary.BigEndian.PutUint32(frame, uint32(n+1))
		frame[4] = FrameFwdData
		copy(frame[fwdHeader:], p[:n])
		if _, err := c.st.Write(frame[:fwdHeader+n]); err != nil {
			return total, c.fail(err)
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

// CloseWrite sends the FrameFwdCloseWrite frame. This side can still read.
// A second call does nothing.
func (c *ForwardConn) CloseWrite() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.writeErr(); err != nil {
		if errors.Is(err, errWriteAfterCloseWrite) {
			return nil
		}
		return err
	}
	frame := [fwdHeader]byte{0, 0, 0, 1, FrameFwdCloseWrite}
	if _, err := c.st.Write(frame[:]); err != nil {
		return c.fail(err)
	}
	c.mu.Lock()
	c.wdone = true
	c.mu.Unlock()
	return nil
}

// Close closes the stream. If both sides did not send FrameFwdCloseWrite
// yet, the peer sees an abort. After Close, Read, Write and CloseWrite
// return net.ErrClosed. A second call does nothing.
func (c *ForwardConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	// A yamux stream that this side closed still gives the data of the
	// peer to Read, so a Read that waits would not stop. The deadline
	// stops it, and it also stops watch.
	_ = c.st.SetReadDeadline(time.Now())
	return c.st.Close()
}

// readErr is the error of Read in the current state, or nil.
func (c *ForwardConn) readErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.closed:
		return net.ErrClosed
	case c.rdone:
		return io.EOF
	default:
		return c.err
	}
}

// writeErr is the error of Write in the current state, or nil.
func (c *ForwardConn) writeErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.closed:
		return net.ErrClosed
	case c.wdone:
		return errWriteAfterCloseWrite
	default:
		return c.err
	}
}

// fail handles an error of the stream: the error aborts the stream.
func (c *ForwardConn) fail(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = errors.New("the stream ended with no close-write frame")
	}
	return c.abort(err)
}

// abort records the cause of an abort and closes the stream, so that the
// peer sees the abort. The deadline stops a Read on this side that waits.
// abort returns the error of the abort. Only the first cause is kept.
// After Close, abort does nothing and returns net.ErrClosed.
func (c *ForwardConn) abort(cause error) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return net.ErrClosed
	}
	first := c.err == nil
	if first {
		c.err = fmt.Errorf("%w: %v", ErrForwardAborted, cause)
	}
	err := c.err
	c.mu.Unlock()
	if first {
		_ = c.st.SetReadDeadline(time.Now())
		_ = c.st.Close()
	}
	return err
}
