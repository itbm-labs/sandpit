package helperproto

import (
	"bytes"
	"io"
	"net"
	"net/netip"
	"slices"
	"testing"
)

func pair(t *testing.T) (*Session, *Session) {
	t.Helper()
	a, b := net.Pipe()
	type res struct {
		s   *Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := Server(b, Hello{SandboxID: "abc", HelperPID: 7})
		ch <- res{s, err}
	}()
	c, h, err := Client(a)
	if err != nil {
		t.Fatal(err)
	}
	if h.SandboxID != "abc" || h.HelperPID != 7 {
		t.Fatalf("bad hello %+v", h)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	return c, r.s
}

func TestStreams(t *testing.T) {
	daemon, helper := pair(t)
	defer daemon.Close()
	defer helper.Close()
	want := StreamHeader{Type: TypeTCP, Src: netip.MustParseAddrPort("192.168.127.2:40000"), Dst: netip.MustParseAddrPort("1.2.3.4:443")}
	go func() {
		c, err := helper.Open(want)
		if err != nil {
			return
		}
		c.Write([]byte("hello"))
		c.Close()
	}()
	h, c, err := daemon.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if h != want {
		t.Fatalf("got %+v want %+v", h, want)
	}
	b, _ := io.ReadAll(c)
	if string(b) != "hello" {
		t.Fatalf("got %q", b)
	}
}

func TestControl(t *testing.T) {
	daemon, helper := pair(t)
	defer daemon.Close()
	defer helper.Close()
	go func() {
		h, c, err := helper.Accept()
		if err != nil || h.Type != TypeControl {
			return
		}
		var req ControlRequest
		ReadJSON(c, &req)
		WriteJSON(c, ControlResponse{OK: true, State: "running", GuestPID: 42})
		c.Close()
	}()
	resp, err := daemon.Control(ControlRequest{Op: OpStatus})
	if err != nil || resp.GuestPID != 42 {
		t.Fatalf("resp %+v err %v", resp, err)
	}
}

func TestFrameLimit(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("want error for a large frame")
	}
	buf.Reset()
	buf.Write([]byte{0xff, 0xff, 0xff, 0xff})
	if _, err := ReadFrame(&buf); err == nil {
		t.Fatal("want error for a large frame header")
	}
}

func FuzzReadJSON(f *testing.F) {
	var buf bytes.Buffer
	WriteJSON(&buf, StreamHeader{Type: TypeDNS, Transport: "udp"})
	f.Add(buf.Bytes())
	f.Add([]byte{0, 0, 0, 2, '{', '}'})
	f.Fuzz(func(t *testing.T, b []byte) {
		var h StreamHeader
		_ = ReadJSON(bytes.NewReader(b), &h)
	})
}

// TestHelloFeatures checks that Server sends the features of the caller
// with the features of the protocol, each one time.
func TestHelloFeatures(t *testing.T) {
	a, b := net.Pipe()
	errc := make(chan error, 1)
	go func() {
		s, err := Server(b, Hello{SandboxID: "abc", Backend: "libkrun", Features: []string{FeatureVM, FeatureHalfClose}})
		if s != nil {
			defer s.Close()
		}
		errc <- err
	}()
	c, h, err := Client(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if h.Backend != "libkrun" || !slices.Equal(h.Features, []string{FeatureHalfClose, FeatureVM}) {
		t.Errorf("hello %+v", h)
	}
}
