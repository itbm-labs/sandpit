package guestproto

import (
	"bytes"
	"io"
	"net"
	"testing"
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
