package guestproto

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

type echo struct{}

func (echo) Serve(req Request, st net.Conn) {
	defer st.Close()
	switch req.Op {
	case OpHello:
		WriteJSON(st, Response{OK: true, Version: Version})
	case OpFilesGet:
		WriteJSON(st, Response{OK: true})
		st.Write([]byte("tar-data"))
	default:
		WriteJSON(st, Response{OK: false, Error: "unknown op"})
	}
}

func TestClient(t *testing.T) {
	a, b := net.Pipe()
	go Serve(b, echo{})
	c, hello, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if hello.Version != Version {
		t.Fatalf("bad hello %+v", hello)
	}
	st, _, err := c.Stream(Request{Op: OpFilesGet, Path: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(st)
	if string(data) != "tar-data" {
		t.Fatalf("got %q", data)
	}
	if _, err := c.Call(Request{Op: "nope"}); err == nil || err.Error() != "unknown op" {
		t.Fatalf("want guest error, got %v", err)
	}
}

// A stream that the guest opens is a protocol error: the daemon ends the
// session, so that the guest cannot make it hold the data of the stream.
func TestClientRefusesGuestStreams(t *testing.T) {
	a, b := net.Pipe()
	guest := make(chan *yamux.Session, 1)
	go func() {
		ys, err := yamux.Server(b, yamuxConfig())
		if err != nil {
			close(guest)
			return
		}
		st, err := ys.AcceptStream()
		if err != nil {
			close(guest)
			return
		}
		var req Request
		_ = ReadJSON(st, &req)
		_ = WriteJSON(st, Response{OK: true, Version: Version})
		_ = st.Close()
		guest <- ys
	}()
	c, _, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ys := <-guest
	if ys == nil {
		t.Fatal("the fake guest failed")
	}
	defer ys.Close()
	go func() {
		for range 8 {
			st, err := ys.OpenStream()
			if err != nil {
				return
			}
			go func() { _, _ = st.Write(make([]byte, 128<<10)) }()
		}
	}()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session goes on after the guest opened streams")
	}
	if _, err := c.Call(Request{Op: OpHealth}); err == nil {
		t.Fatal("a call worked on the closed session")
	}
}

func TestTyped(t *testing.T) {
	var buf bytes.Buffer
	WriteTyped(&buf, FrameStdout, []byte("hi"))
	typ, data, err := ReadTyped(&buf)
	if err != nil || typ != FrameStdout || string(data) != "hi" {
		t.Fatalf("got %d %q %v", typ, data, err)
	}
}

func FuzzReadTyped(f *testing.F) {
	f.Add([]byte{0, 0, 0, 3, 1, 'h', 'i'})
	f.Add([]byte{0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _, _ = ReadTyped(bytes.NewReader(b))
		var r Request
		_ = ReadJSON(bytes.NewReader(b), &r)
	})
}
