package guestproto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// fwdGuest is a fake guest agent. It answers OpHello, and gives each
// OpPortForward stream to fn after an OK Response.
type fwdGuest struct {
	fn func(st net.Conn)
}

func (g fwdGuest) Serve(req Request, st net.Conn) {
	switch req.Op {
	case OpHello:
		_ = WriteJSON(st, Response{OK: true, Version: Version})
		_ = st.Close()
	case OpPortForward:
		_ = WriteJSON(st, Response{OK: true})
		g.fn(st)
	default:
		_ = WriteJSON(st, Response{Error: "unknown operation"})
		_ = st.Close()
	}
}

// fwdSession starts a fake guest with fn and a client with cfg. It returns
// the client.
func fwdSession(t *testing.T, cfg ClientConfig, fn func(st net.Conn)) *Client {
	t.Helper()
	a, b := net.Pipe()
	go func() { _ = Serve(b, fwdGuest{fn: fn}) }()
	c, _, err := NewClientWithConfig(a, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// openForward opens an OpPortForward stream on c.
func openForward(t *testing.T, c *Client) *ForwardConn {
	t.Helper()
	st, _, err := c.Stream(Request{Op: OpPortForward, GuestPort: 3000})
	if err != nil {
		t.Fatal(err)
	}
	fc := NewForwardConn(st)
	t.Cleanup(func() { _ = fc.Close() })
	return fc
}

// fwdPair starts a fake guest that runs guest on its end of one
// OpPortForward stream, and returns the daemon end.
func fwdPair(t *testing.T, cfg ClientConfig, guest func(fc *ForwardConn)) *ForwardConn {
	t.Helper()
	c := fwdSession(t, cfg, func(st net.Conn) { guest(NewForwardConn(st)) })
	return openForward(t, c)
}

// randomData returns n bytes that are not all the same.
func randomData(n int) []byte {
	r := rand.New(rand.NewPCG(1, uint64(n)))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// writeChunks writes data to w in pieces of random sizes.
func writeChunks(w io.Writer, data []byte) error {
	r := rand.New(rand.NewPCG(2, uint64(len(data))))
	for len(data) > 0 {
		n := min(len(data), 1+r.IntN(3*MaxFwdData))
		if _, err := w.Write(data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

// wait gets one value from ch, or stops the test after 10 seconds.
func wait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout: %s", what)
		panic("unreachable")
	}
}

// Data goes through the stream in both directions without change. The
// data is larger than the stream window and than MaxFwdData.
func TestForwardRoundTrip(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  ClientConfig
	}{
		{"default window", ClientConfig{}},
		{"256 KiB window", ClientConfig{MaxStreamWindow: 256 << 10}},
	} {
		t.Run(c.name, func(t *testing.T) {
			guestErr := make(chan error, 1)
			fc := fwdPair(t, c.cfg, func(fc *ForwardConn) {
				defer fc.Close()
				if _, err := io.Copy(fc, fc); err != nil {
					guestErr <- err
					return
				}
				guestErr <- fc.CloseWrite()
			})
			data := randomData(3<<20 + 12345)
			writeErr := make(chan error, 1)
			go func() {
				if err := writeChunks(fc, data); err != nil {
					writeErr <- err
					return
				}
				writeErr <- fc.CloseWrite()
			}()
			got, err := io.ReadAll(fc)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("got %d bytes back, want the %d bytes that were sent", len(got), len(data))
			}
			if err := wait(t, writeErr, "daemon write"); err != nil {
				t.Fatalf("daemon write: %v", err)
			}
			if err := wait(t, guestErr, "guest echo"); err != nil {
				t.Fatalf("guest echo: %v", err)
			}
		})
	}
}

// The daemon closes its write side first. The guest then sends its answer
// after it read all data.
func TestForwardHalfCloseDaemonFirst(t *testing.T) {
	answer := randomData(700 << 10)
	guestGot := make(chan []byte, 1)
	guestErr := make(chan error, 1)
	fc := fwdPair(t, ClientConfig{MaxStreamWindow: 256 << 10}, func(fc *ForwardConn) {
		defer fc.Close()
		req, err := io.ReadAll(fc)
		guestGot <- req
		if err != nil {
			guestErr <- err
			return
		}
		if err := writeChunks(fc, answer); err != nil {
			guestErr <- err
			return
		}
		guestErr <- fc.CloseWrite()
	})
	if _, err := fc.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if err := fc.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := fc.CloseWrite(); err != nil {
		t.Fatalf("a second CloseWrite: %v", err)
	}
	if _, err := fc.Write([]byte("more")); err == nil || errors.Is(err, ErrForwardAborted) {
		t.Fatalf("Write after CloseWrite gives %v, want a write error", err)
	}
	got, err := io.ReadAll(fc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, answer) {
		t.Fatalf("got %d bytes, want %d", len(got), len(answer))
	}
	if req := wait(t, guestGot, "guest read"); string(req) != "request" {
		t.Fatalf("the guest got %q", req)
	}
	if err := wait(t, guestErr, "guest answer"); err != nil {
		t.Fatalf("guest: %v", err)
	}
}

// The guest closes its write side first, and then reads the data of the
// daemon.
func TestForwardHalfCloseGuestFirst(t *testing.T) {
	data := randomData(700 << 10)
	guestGot := make(chan []byte, 1)
	guestErr := make(chan error, 1)
	fc := fwdPair(t, ClientConfig{MaxStreamWindow: 256 << 10}, func(fc *ForwardConn) {
		defer fc.Close()
		if _, err := fc.Write([]byte("banner")); err != nil {
			guestErr <- err
			return
		}
		if err := fc.CloseWrite(); err != nil {
			guestErr <- err
			return
		}
		got, err := io.ReadAll(fc)
		guestGot <- got
		guestErr <- err
	})
	got, err := io.ReadAll(fc)
	if err != nil || string(got) != "banner" {
		t.Fatalf("got %q, %v", got, err)
	}
	if err := writeChunks(fc, data); err != nil {
		t.Fatal(err)
	}
	if err := fc.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got := wait(t, guestGot, "guest read"); !bytes.Equal(got, data) {
		t.Fatalf("the guest got %d bytes, want %d", len(got), len(data))
	}
	if err := wait(t, guestErr, "guest read"); err != nil {
		t.Fatalf("guest: %v", err)
	}
}

// A half-close does not use the yamux half-close, so the yamux close
// timeout does not reset the stream.
func TestForwardHalfCloseNoYamuxTimeout(t *testing.T) {
	cfg := yamuxConfig()
	cfg.StreamCloseTimeout = 50 * time.Millisecond
	a, b := net.Pipe()
	cs, err := yamux.Client(a, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	ss, err := yamux.Server(b, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	pair := func() (net.Conn, net.Conn) {
		t.Helper()
		accepted := make(chan net.Conn, 1)
		go func() {
			st, err := ss.AcceptStream()
			if err != nil {
				close(accepted)
				return
			}
			accepted <- st
		}()
		st, err := cs.OpenStream()
		if err != nil {
			t.Fatal(err)
		}
		peer := wait(t, accepted, "accept")
		if peer == nil {
			t.Fatal("accept failed")
		}
		return st, peer
	}

	// The test is valid only if a yamux half-close resets the stream with
	// this config.
	st, peer := pair()
	_ = st.Close()
	reset := make(chan error, 1)
	go func() {
		for {
			if _, err := peer.Write([]byte("x")); err != nil {
				reset <- err
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if err := wait(t, reset, "reset after a yamux half-close"); !errors.Is(err, yamux.ErrConnectionReset) {
		t.Fatalf("a write after a yamux half-close gives %v, want a reset", err)
	}

	st, peer = pair()
	d, g := NewForwardConn(st), NewForwardConn(peer)
	defer d.Close()
	defer g.Close()
	if err := d.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(g); err != nil || len(b) != 0 {
		t.Fatalf("got %q, %v", b, err)
	}
	time.Sleep(300 * time.Millisecond)
	data := randomData(300 << 10)
	go func() {
		_ = writeChunks(g, data)
		_ = g.CloseWrite()
	}()
	got, err := io.ReadAll(d)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes and %v after the half-close, want %d bytes", len(got), err, len(data))
	}
}

// A stream that ends with no close-write frame is an abort. The side that
// sees it closes the stream, so its writes fail too.
func TestForwardAbortPeerCloses(t *testing.T) {
	fc := fwdPair(t, ClientConfig{}, func(fc *ForwardConn) {
		_, _ = fc.Write([]byte("partial"))
		_ = fc.Close()
	})
	got, err := io.ReadAll(fc)
	if string(got) != "partial" || !errors.Is(err, ErrForwardAborted) {
		t.Fatalf("got %q, %v; want the data and an abort", got, err)
	}
	if _, err := fc.Read(make([]byte, 1)); !errors.Is(err, ErrForwardAborted) {
		t.Fatalf("a second Read gives %v", err)
	}
	if _, err := fc.Write([]byte("x")); !errors.Is(err, ErrForwardAborted) {
		t.Fatalf("Write after an abort gives %v", err)
	}
	if err := fc.CloseWrite(); !errors.Is(err, ErrForwardAborted) {
		t.Fatalf("CloseWrite after an abort gives %v", err)
	}
}

// The guest sees an abort when the daemon closes the stream before its
// close-write frame.
func TestForwardAbortDaemonCloses(t *testing.T) {
	guestErr := make(chan error, 1)
	fc := fwdPair(t, ClientConfig{}, func(fc *ForwardConn) {
		defer fc.Close()
		_, err := io.ReadAll(fc)
		guestErr <- err
	})
	if _, err := fc.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := fc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, guestErr, "guest read"); !errors.Is(err, ErrForwardAborted) {
		t.Fatalf("the guest got %v, want an abort", err)
	}
	if _, err := fc.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Write after Close gives %v", err)
	}
	if _, err := fc.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Read after Close gives %v", err)
	}
	if err := fc.CloseWrite(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("CloseWrite after Close gives %v", err)
	}
	if err := fc.Close(); err != nil {
		t.Fatalf("a second Close gives %v", err)
	}
}

// After the close-write frame of the peer, Read reads no more frames. A
// side that still writes then sees the abort of the peer in Write.
func TestForwardAbortAfterHalfClose(t *testing.T) {
	t.Run("the daemon writes", func(t *testing.T) {
		fc := fwdPair(t, ClientConfig{MaxStreamWindow: 256 << 10}, func(fc *ForwardConn) {
			_ = fc.CloseWrite()
			// Read only a part of the data, then go away.
			_, _ = io.ReadFull(fc, make([]byte, 1000))
			_ = fc.Close()
		})
		if b, err := io.ReadAll(fc); err != nil || len(b) != 0 {
			t.Fatalf("got %q, %v", b, err)
		}
		writeErr := make(chan error, 1)
		go func() {
			for {
				if _, err := fc.Write(make([]byte, 32<<10)); err != nil {
					writeErr <- err
					return
				}
			}
		}()
		if err := wait(t, writeErr, "write error after the abort"); !errors.Is(err, ErrForwardAborted) {
			t.Fatalf("Write gives %v, want an abort", err)
		}
	})
	t.Run("the guest writes", func(t *testing.T) {
		guestErr := make(chan error, 1)
		fc := fwdPair(t, ClientConfig{MaxStreamWindow: 256 << 10}, func(fc *ForwardConn) {
			defer fc.Close()
			if b, err := io.ReadAll(fc); err != nil || len(b) != 0 {
				guestErr <- errors.New("bad read")
				return
			}
			for {
				if _, err := fc.Write(make([]byte, 32<<10)); err != nil {
					guestErr <- err
					return
				}
			}
		})
		if err := fc.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(fc, make([]byte, 1000)); err != nil {
			t.Fatal(err)
		}
		if err := fc.Close(); err != nil {
			t.Fatal(err)
		}
		if err := wait(t, guestErr, "guest write error"); !errors.Is(err, ErrForwardAborted) {
			t.Fatalf("the guest Write gives %v, want an abort", err)
		}
	})
}

// The end of the session aborts the streams.
func TestForwardAbortSessionEnds(t *testing.T) {
	guestErr := make(chan error, 1)
	c := fwdSession(t, ClientConfig{}, func(st net.Conn) {
		fc := NewForwardConn(st)
		defer fc.Close()
		_, err := io.ReadAll(fc)
		guestErr <- err
	})
	fc := openForward(t, c)
	if _, err := fc.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if err := wait(t, guestErr, "guest read"); !errors.Is(err, ErrForwardAborted) {
		t.Fatalf("the guest got %v, want an abort", err)
	}
	if _, err := io.ReadAll(fc); !errors.Is(err, ErrForwardAborted) {
		t.Fatalf("the daemon got %v, want an abort", err)
	}
}

// Close stops a Read and a Write that wait.
func TestForwardCloseStopsWaits(t *testing.T) {
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	fc := fwdPair(t, ClientConfig{MaxStreamWindow: 256 << 10}, func(fc *ForwardConn) {
		// Read nothing and write nothing until the test ends.
		<-done
		_ = fc.Close()
	})
	readErr := make(chan error, 1)
	go func() {
		_, err := fc.Read(make([]byte, 10))
		readErr <- err
	}()
	writeErr := make(chan error, 1)
	go func() {
		_, err := fc.Write(make([]byte, 2<<20))
		writeErr <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := fc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, readErr, "Read after Close"); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Read gives %v, want net.ErrClosed", err)
	}
	if err := wait(t, writeErr, "Write after Close"); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Write gives %v, want net.ErrClosed", err)
	}
}

// watchers counts the goroutines that run ForwardConn.watch.
func watchers() int {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), "(*ForwardConn).watch(")
}

// After a correct end and after an abort, both sides free the yamux stream
// and stop their goroutines. The session stays open.
func TestForwardStreamEnds(t *testing.T) {
	for _, c := range []struct {
		name  string
		abort bool
	}{
		{"correct end", false},
		{"abort", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			guestDone := make(chan error, 1)
			client := fwdSession(t, ClientConfig{}, func(st net.Conn) {
				fc := NewForwardConn(st)
				defer fc.Close()
				b, err := io.ReadAll(fc)
				if err == nil {
					_, err = fc.Write(b)
				}
				if err == nil {
					err = fc.CloseWrite()
				}
				guestDone <- err
			})
			fc := openForward(t, client)
			if _, err := fc.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			if c.abort {
				_ = fc.Close()
				if err := wait(t, guestDone, "guest"); !errors.Is(err, ErrForwardAborted) {
					t.Fatalf("the guest got %v, want an abort", err)
				}
			} else {
				if err := fc.CloseWrite(); err != nil {
					t.Fatal(err)
				}
				if got, err := io.ReadAll(fc); string(got) != "ping" || err != nil {
					t.Fatalf("got %q, %v", got, err)
				}
				if err := wait(t, guestDone, "guest"); err != nil {
					t.Fatalf("guest: %v", err)
				}
				_ = fc.Close()
			}
			deadline := time.Now().Add(10 * time.Second)
			for client.impl.ys.NumStreams() != 0 || watchers() != 0 {
				if time.Now().After(deadline) {
					t.Fatalf("%d streams and %d watch goroutines stay", client.impl.ys.NumStreams(), watchers())
				}
				time.Sleep(10 * time.Millisecond)
			}
			select {
			case <-client.Done():
				t.Fatal("the session ended")
			default:
			}
		})
	}
}

// frame makes one raw frame.
func frame(typ byte, data []byte) []byte {
	b := make([]byte, 5+len(data))
	binary.BigEndian.PutUint32(b, uint32(len(data)+1))
	b[4] = typ
	copy(b[5:], data)
	return b
}

// header makes a raw frame header that gives n bytes of data.
func header(typ byte, n uint32) []byte {
	b := make([]byte, 5)
	binary.BigEndian.PutUint32(b, n+1)
	b[4] = typ
	return b
}

// Frames that are not correct abort the stream. The daemon then closes the
// stream, so the guest sees the end too.
func TestForwardBadFrames(t *testing.T) {
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	ok := frame(FrameFwdData, []byte("ok"))
	for _, c := range []struct {
		name string
		raw  []byte
		// end tells that the guest closes the stream after raw.
		end  bool
		want string
	}{
		{name: "unknown type", raw: cat(ok, frame(FrameStdout, []byte("x"))), want: "ok"},
		{name: "unknown type with no data", raw: cat(ok, frame(99, nil)), want: "ok"},
		// Only the header comes, so the daemon must not wait for the data.
		{name: "oversize data", raw: cat(ok, header(FrameFwdData, MaxFwdData+1)), want: "ok"},
		{name: "largest length", raw: cat(ok, []byte{0xff, 0xff, 0xff, 0xff, FrameFwdData}), want: "ok"},
		{name: "close-write with data", raw: cat(ok, frame(FrameFwdCloseWrite, []byte("x"))), want: "ok"},
		{name: "empty frame", raw: cat(ok, []byte{0, 0, 0, 0}, ok), want: "ok"},
		{name: "end with no close-write", raw: ok, end: true, want: "ok"},
		{name: "end in a header", raw: cat(ok, []byte{0, 0, 0}), end: true, want: "ok"},
		{name: "end in the data", raw: cat(ok, header(FrameFwdData, 10), []byte("abc")), end: true, want: "okabc"},
	} {
		t.Run(c.name, func(t *testing.T) {
			guestEnd := make(chan error, 1)
			fc := fwdPair(t, ClientConfig{}, func(fc *ForwardConn) {
				st := fc.st
				defer st.Close()
				if _, err := st.Write(c.raw); err != nil {
					guestEnd <- err
					return
				}
				if c.end {
					guestEnd <- nil
					return
				}
				// The daemon must close the stream.
				_, err := io.Copy(io.Discard, st)
				guestEnd <- err
			})
			got, err := io.ReadAll(fc)
			if string(got) != c.want || !errors.Is(err, ErrForwardAborted) {
				t.Fatalf("got %q, %v; want %q and an abort", got, err, c.want)
			}
			if _, err := fc.Write([]byte("x")); !errors.Is(err, ErrForwardAborted) {
				t.Fatalf("Write after the abort gives %v", err)
			}
			if err := wait(t, guestEnd, "the end of the stream in the guest"); err != nil {
				t.Fatalf("guest: %v", err)
			}
		})
	}
}

// Data after the close-write frame aborts the stream, although Read already
// returned io.EOF.
func TestForwardDataAfterCloseWrite(t *testing.T) {
	guestEnd := make(chan error, 1)
	fc := fwdPair(t, ClientConfig{}, func(fc *ForwardConn) {
		st := fc.st
		defer st.Close()
		if _, err := st.Write(append(frame(FrameFwdCloseWrite, nil), frame(FrameFwdData, []byte("late"))...)); err != nil {
			guestEnd <- err
			return
		}
		_, err := io.Copy(io.Discard, st)
		guestEnd <- err
	})
	if b, err := io.ReadAll(fc); err != nil || len(b) != 0 {
		t.Fatalf("got %q, %v", b, err)
	}
	if err := wait(t, guestEnd, "the end of the stream in the guest"); err != nil {
		t.Fatalf("guest: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := fc.Write([]byte("x"))
		if errors.Is(err, ErrForwardAborted) {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("Write gives %v, want an abort", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// memConn is a net.Conn that reads from r and writes to w.
type memConn struct {
	r io.Reader
	w io.Writer
}

func (c *memConn) Read(p []byte) (int, error) {
	if c.r == nil {
		return 0, io.EOF
	}
	return c.r.Read(p)
}

func (c *memConn) Write(p []byte) (int, error) {
	if c.w == nil {
		return len(p), nil
	}
	return c.w.Write(p)
}

func (c *memConn) Close() error                     { return nil }
func (c *memConn) LocalAddr() net.Addr              { return &net.UnixAddr{Name: "local", Net: "unix"} }
func (c *memConn) RemoteAddr() net.Addr             { return &net.UnixAddr{Name: "remote", Net: "unix"} }
func (c *memConn) SetDeadline(time.Time) error      { return nil }
func (c *memConn) SetReadDeadline(time.Time) error  { return nil }
func (c *memConn) SetWriteDeadline(time.Time) error { return nil }

// Write sends at most MaxFwdData bytes in each frame, and CloseWrite sends
// one empty close-write frame.
func TestForwardFrameSizes(t *testing.T) {
	var out bytes.Buffer
	fc := NewForwardConn(&memConn{w: &out})
	data := randomData(3*MaxFwdData + 10)
	if n, err := fc.Write(data); n != len(data) || err != nil {
		t.Fatalf("Write gives %d, %v", n, err)
	}
	if n, err := fc.Write(nil); n != 0 || err != nil {
		t.Fatalf("an empty Write gives %d, %v", n, err)
	}
	if err := fc.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := fc.Write([]byte("x")); err == nil {
		t.Fatal("Write after CloseWrite works")
	}
	if err := fc.CloseWrite(); err != nil {
		t.Fatalf("a second CloseWrite gives %v", err)
	}
	var sizes []int
	var got []byte
	for {
		typ, b, err := ReadTyped(&out)
		if err != nil {
			t.Fatalf("after %v: %v", sizes, err)
		}
		if typ == FrameFwdCloseWrite {
			if len(b) != 0 {
				t.Fatalf("close-write frame with %d bytes", len(b))
			}
			break
		}
		if typ != FrameFwdData {
			t.Fatalf("frame type %d", typ)
		}
		sizes = append(sizes, len(b))
		got = append(got, b...)
	}
	if out.Len() != 0 {
		t.Fatalf("%d bytes after the close-write frame", out.Len())
	}
	if want := []int{MaxFwdData, MaxFwdData, MaxFwdData, 10}; !equalInts(sizes, want) {
		t.Fatalf("frame sizes %v, want %v", sizes, want)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("the data changed")
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The data of two Write calls at the same time does not mix.
func TestForwardConcurrentWrites(t *testing.T) {
	var out bytes.Buffer
	var mu sync.Mutex
	fc := NewForwardConn(&memConn{w: writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return out.Write(p)
	})})
	a := bytes.Repeat([]byte("a"), 5*MaxFwdData)
	b := bytes.Repeat([]byte("b"), 5*MaxFwdData)
	var wg sync.WaitGroup
	for _, d := range [][]byte{a, b} {
		wg.Go(func() {
			if _, err := fc.Write(d); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := fc.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(NewForwardConn(&memConn{r: &out}))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, append(a, b...)) && !bytes.Equal(got, append(b, a...)) {
		t.Fatal("the data of the two writes is mixed")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestClientYamuxConfig(t *testing.T) {
	if got := yamuxConfig().MaxStreamWindowSize; got != 1<<20 {
		t.Errorf("the default window is %d, want 1 MiB", got)
	}
	for _, c := range []struct {
		window, want uint32
	}{
		{0, 1 << 20},
		{256 << 10, 256 << 10},
		{4 << 20, 4 << 20},
	} {
		yc, err := clientYamuxConfig(ClientConfig{MaxStreamWindow: c.window})
		if err != nil {
			t.Fatalf("window %d: %v", c.window, err)
		}
		if yc.MaxStreamWindowSize != c.want {
			t.Errorf("window %d gives %d, want %d", c.window, yc.MaxStreamWindowSize, c.want)
		}
		if err := yamux.VerifyConfig(yc); err != nil {
			t.Errorf("window %d: yamux refuses the config: %v", c.window, err)
		}
	}
	if _, err := clientYamuxConfig(ClientConfig{MaxStreamWindow: 256<<10 - 1}); err == nil {
		t.Error("a window smaller than 256 KiB works")
	}
}

// A window that is too small is an error, and the connection is closed.
func TestNewClientWithConfigBadWindow(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	if _, _, err := NewClientWithConfig(a, ClientConfig{MaxStreamWindow: 1000}); err == nil {
		t.Fatal("a window of 1000 bytes works")
	}
	if _, err := b.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection is open: %v", err)
	}
}

// countConn counts the bytes of the Write calls that are complete.
type countConn struct {
	net.Conn
	n *atomic.Int64
}

func (c *countConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// MaxStreamWindow limits the data that the guest can send before the
// daemon reads it.
func TestForwardStreamWindow(t *testing.T) {
	run := func(t *testing.T, cfg ClientConfig) (*atomic.Int64, *ForwardConn) {
		var sent atomic.Int64
		fc := fwdPair(t, cfg, func(fc *ForwardConn) {
			g := NewForwardConn(&countConn{Conn: fc.st, n: &sent})
			defer g.Close()
			_, _ = g.Write(make([]byte, 4<<20))
		})
		// Read a small part, so that the daemon can send a window update.
		if _, err := io.ReadFull(fc, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		return &sent, fc
	}
	t.Run("256 KiB", func(t *testing.T) {
		sent, fc := run(t, ClientConfig{MaxStreamWindow: 256 << 10})
		time.Sleep(300 * time.Millisecond)
		if n := sent.Load(); n > 256<<10 {
			t.Fatalf("the guest sent %d bytes before the daemon read them, want at most 256 KiB", n)
		}
		_ = fc.Close()
	})
	// The default window is larger, so the guest can send more.
	t.Run("default", func(t *testing.T) {
		sent, fc := run(t, ClientConfig{})
		deadline := time.Now().Add(10 * time.Second)
		for sent.Load() <= 512<<10 {
			if time.Now().After(deadline) {
				t.Fatalf("the guest sent only %d bytes", sent.Load())
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = fc.Close()
	})
}

// parseForward is a simple model of the frames that Read accepts. It gives
// the data that Read returns, and tells if the stream ends correctly.
func parseForward(in []byte) (data []byte, eof bool) {
	for {
		if len(in) < 5 {
			return data, false
		}
		n := binary.BigEndian.Uint32(in)
		typ := in[4]
		in = in[5:]
		if n == 0 {
			return data, false
		}
		switch typ {
		case FrameFwdData:
			if n-1 > MaxFwdData {
				return data, false
			}
			k := int(n - 1)
			if k > len(in) {
				return append(data, in...), false
			}
			data = append(data, in[:k]...)
			in = in[k:]
		case FrameFwdCloseWrite:
			return data, n == 1
		default:
			return data, false
		}
	}
}

func FuzzForwardFrames(f *testing.F) {
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	cw := frame(FrameFwdCloseWrite, nil)
	f.Add(cat(frame(FrameFwdData, []byte("hello")), cw), uint16(3))
	f.Add(cw, uint16(0))
	f.Add([]byte{}, uint16(0))
	f.Add(cat(frame(FrameFwdData, nil), frame(FrameFwdData, []byte("a")), cw), uint16(100))
	f.Add(cat(header(FrameFwdData, MaxFwdData+1), []byte("x")), uint16(10))
	f.Add(frame(FrameStdout, []byte("x")), uint16(1))
	f.Add(frame(FrameFwdCloseWrite, []byte("x")), uint16(1))
	f.Add(cat(cw, frame(FrameFwdData, []byte("late"))), uint16(1))
	f.Add(cat(header(FrameFwdData, 10), []byte("abc")), uint16(2))
	f.Add([]byte{0, 0, 0, 0, 0}, uint16(1))
	f.Fuzz(func(t *testing.T, in []byte, size uint16) {
		// Large inputs make each run slow and add nothing: the other tests
		// send frames of MaxFwdData bytes.
		if len(in) > 64<<10 {
			return
		}
		// Read the frames with a buffer of 1 to 4096 bytes. The watch
		// goroutine can read after the function returns, and the fuzzer
		// then changes in. Thus give the ForwardConn a copy of in.
		buf := make([]byte, int(size)%4096+1)
		fc := NewForwardConn(&memConn{r: bytes.NewReader(bytes.Clone(in))})
		var got []byte
		var err error
		for err == nil {
			var n int
			n, err = fc.Read(buf)
			if n > len(buf) {
				t.Fatalf("Read gives %d bytes for a buffer of %d", n, len(buf))
			}
			got = append(got, buf[:n]...)
		}
		_ = fc.Close()
		want, eof := parseForward(in)
		if !bytes.Equal(got, want) {
			t.Fatalf("Read gives %d bytes, want %d", len(got), len(want))
		}
		if eof && err != io.EOF {
			t.Fatalf("a correct stream gives %v", err)
		}
		if !eof && !errors.Is(err, ErrForwardAborted) {
			t.Fatalf("a bad stream gives %v, want an abort", err)
		}

		// The data of in goes through Write and Read without change.
		var out bytes.Buffer
		w := NewForwardConn(&memConn{w: &out})
		if n, err := w.Write(in); n != len(in) || err != nil {
			t.Fatalf("Write gives %d, %v", n, err)
		}
		if err := w.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		back, err := io.ReadAll(NewForwardConn(&memConn{r: &out}))
		if err != nil || !bytes.Equal(back, in) {
			t.Fatalf("the round trip gives %d bytes and %v, want %d bytes", len(back), err, len(in))
		}
	})
}
