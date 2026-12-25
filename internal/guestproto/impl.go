package guestproto

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/hashicorp/yamux"
)

func writeFrame(w io.Writer, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("frame of %d bytes is larger than %d", len(payload), MaxFrame)
	}
	buf := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(buf, uint32(len(payload)))
	copy(buf[4:], payload)
	_, err := w.Write(buf)
	return err
}

func readFrame(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxFrame {
		return nil, fmt.Errorf("frame of %d bytes is larger than %d", n, MaxFrame)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return buf, nil
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFrame(w, b)
}

func readJSON(r io.Reader, v any) error {
	b, err := readFrame(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeTyped(w io.Writer, typ byte, data []byte) error {
	if len(data)+1 > MaxFrame {
		return fmt.Errorf("frame of %d bytes is larger than %d", len(data)+1, MaxFrame)
	}
	buf := make([]byte, 5+len(data))
	binary.BigEndian.PutUint32(buf, uint32(len(data)+1))
	buf[4] = typ
	copy(buf[5:], data)
	_, err := w.Write(buf)
	return err
}

func readTyped(r io.Reader) (byte, []byte, error) {
	b, err := readFrame(r)
	if err != nil {
		return 0, nil, err
	}
	if len(b) == 0 {
		return 0, nil, errors.New("empty attach frame")
	}
	return b[0], b[1:], nil
}

// defaultStreamWindow is the receive window of each stream when the
// ClientConfig gives none. The guest side always uses it.
const defaultStreamWindow = 1 << 20

// minStreamWindow is the smallest receive window that yamux accepts. It is
// also the initial window of each yamux stream.
const minStreamWindow = 256 << 10

func yamuxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.LogOutput = io.Discard
	c.EnableKeepAlive = true
	c.KeepAliveInterval = 15 * time.Second
	c.ConnectionWriteTimeout = 30 * time.Second
	c.MaxStreamWindowSize = defaultStreamWindow
	return c
}

// clientYamuxConfig is yamuxConfig with the settings in cfg.
func clientYamuxConfig(cfg ClientConfig) (*yamux.Config, error) {
	c := yamuxConfig()
	if cfg.MaxStreamWindow != 0 {
		if cfg.MaxStreamWindow < minStreamWindow {
			return nil, fmt.Errorf("stream window of %d bytes is smaller than %d", cfg.MaxStreamWindow, minStreamWindow)
		}
		c.MaxStreamWindowSize = cfg.MaxStreamWindow
	}
	return c, nil
}

type client struct {
	ys   *yamux.Session
	conn net.Conn
}

const callTimeout = 30 * time.Second

func newClient(conn net.Conn) (*Client, Response, error) {
	return newClientWithConfig(conn, ClientConfig{})
}

func newClientWithConfig(conn net.Conn, cfg ClientConfig) (*Client, Response, error) {
	yc, err := clientYamuxConfig(cfg)
	if err != nil {
		conn.Close()
		return nil, Response{}, err
	}
	ys, err := yamux.Client(conn, yc)
	if err != nil {
		conn.Close()
		return nil, Response{}, err
	}
	go refuseStreams(ys)
	c := &Client{impl: &client{ys: ys, conn: conn}}
	resp, err := c.impl.call(context.Background(), Request{Op: OpHello})
	if err != nil {
		c.Close()
		return nil, resp, fmt.Errorf("guest hello: %w", err)
	}
	if resp.Version != Version {
		c.Close()
		return nil, resp, fmt.Errorf("guest protocol version %d, want %d", resp.Version, Version)
	}
	return c, resp, nil
}

// refuseStreams ends the session when the guest opens a stream. Only the
// daemon opens streams. Yamux takes a stream that the guest opens, up to
// the accept backlog, and keeps its data up to the stream window until the
// session ends, so a guest could make the daemon hold a lot of memory. The
// next call of the daemon dials the guest again. (A smaller accept backlog
// would also limit the streams that the daemon opens at the same time.)
func refuseStreams(ys *yamux.Session) {
	st, err := ys.AcceptStream()
	if err != nil {
		return // the session ended
	}
	_ = st.Close()
	_ = ys.Close()
}

// open sends a request on a new stream and reads the response. When ctx
// ends before the response, open closes the stream, so that the guest can
// see that the client has gone and drop the request.
func (c *client) open(ctx context.Context, req Request) (net.Conn, Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, Response{}, err
	}
	st, err := c.ys.OpenStream()
	if err != nil {
		return nil, Response{}, err
	}
	_ = st.SetDeadline(time.Now().Add(callTimeout + time.Duration(req.TimeoutMS)*time.Millisecond))
	// A close of a yamux stream closes only the write side: a read stays
	// blocked. A deadline in the past ends the read and the write.
	stop := context.AfterFunc(ctx, func() { _ = st.SetDeadline(time.Unix(1, 0)) })
	var resp Response
	err = writeJSON(st, req)
	if err == nil {
		err = readJSON(st, &resp)
	}
	if !stop() {
		// The context ended, so the stream has the deadline in the past.
		err = ctx.Err()
	}
	if err != nil {
		st.Close()
		return nil, resp, err
	}
	_ = st.SetDeadline(time.Time{})
	if !resp.OK {
		st.Close()
		msg := resp.Error
		if msg == "" {
			msg = "guest call " + req.Op + " failed"
		}
		return nil, resp, errors.New(msg)
	}
	return st, resp, nil
}

func (c *client) call(ctx context.Context, req Request) (Response, error) {
	st, resp, err := c.open(ctx, req)
	if err != nil {
		return resp, err
	}
	st.Close()
	return resp, nil
}

func (c *client) stream(ctx context.Context, req Request) (net.Conn, Response, error) {
	return c.open(ctx, req)
}

func (c *client) close() error {
	err := c.ys.Close()
	c.conn.Close()
	return err
}

func (c *client) done() <-chan struct{} { return c.ys.CloseChan() }

func serve(conn net.Conn, h Handler) error {
	ys, err := yamux.Server(conn, yamuxConfig())
	if err != nil {
		return err
	}
	defer ys.Close()
	for {
		st, err := ys.AcceptStream()
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, yamux.ErrSessionShutdown) {
				return nil
			}
			return err
		}
		go func() {
			_ = st.SetReadDeadline(time.Now().Add(callTimeout))
			var req Request
			if err := readJSON(st, &req); err != nil {
				st.Close()
				return
			}
			_ = st.SetReadDeadline(time.Time{})
			h.Serve(req, st)
		}()
	}
}
