package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/wsstream"
)

// fakePortManager connects each port to a server of the test.
type fakePortManager struct {
	*fakeManager
	addr string
	err  error
}

func (m *fakePortManager) CheckPortConnect(context.Context, string) error { return m.err }

func (m *fakePortManager) DialPort(ctx context.Context, _ string, port uint16) (portfwd.GuestConn, error) {
	if port == 81 {
		return nil, &sandbox.Error{Code: sandbox.CodeConflict, Reason: sandbox.ReasonPortClosed, Message: "no server listens"}
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp4", m.addr)
	if err != nil {
		return nil, err
	}
	return c.(*net.TCPConn), nil
}

func TestConnectSandboxPort(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conns := make(chan *net.TCPConn, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns <- c.(*net.TCPConn)
		}
	}()
	m := &fakePortManager{fakeManager: newFakeManager(), addr: ln.Addr().String()}
	h := newHarness(t)
	h.withFakeManager() // has no DialPort
	h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "GET", "/v1/sandboxes/box/guest-ports/80/connect", nil)
	h.srv.mgr = m
	const path = "/v1/sandboxes/box/guest-ports/"

	// No upgrade: the sandbox is ready, then not ready.
	if e := h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "GET", path+"80/connect", nil); e.Hint == nil || !strings.Contains(*e.Hint, "sandpit port forward") {
		t.Errorf("error %+v", e)
	}
	h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "GET", path+"0/connect", nil)
	h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "GET", path+"65536/connect", nil)
	m.err = &sandbox.Error{Code: sandbox.CodeConflict, Message: "sandbox box is not running"}
	h.expectError(http.StatusConflict, sandbox.CodeConflict, "GET", path+"80/connect", nil)
	if e := h.expectError(http.StatusConflict, sandbox.CodeConflict, "GET", path+"81/connect", nil, upgradeHdr...); e.Reason == nil || string(*e.Reason) != sandbox.ReasonPortClosed {
		t.Errorf("error %+v", e)
	}

	dial := func() (*wsstream.Conn, *net.TCPConn) {
		ws, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(h.ts.URL, "http")+path+"80/connect", nil)
		if err != nil {
			t.Fatal(err)
		}
		c := wsstream.New(context.Background(), ws)
		t.Cleanup(func() { _ = c.Close() })
		return c, <-conns
	}
	c, srv := dial()
	go func() {
		_, _ = c.Write([]byte("question"))
		_ = c.CloseWrite()
	}()
	if b, err := io.ReadAll(srv); err != nil || string(b) != "question" {
		t.Fatalf("server read %q, %v", b, err)
	}
	_, _ = srv.Write([]byte("answer"))
	_ = srv.Close()
	if b, err := io.ReadAll(c); err != nil || string(b) != "answer" {
		t.Errorf("client read %q, %v", b, err)
	}
	// The server resets: the client gets an error, not the end of the data.
	c, srv = dial()
	_ = srv.SetLinger(0)
	_ = srv.Close()
	if _, err := io.ReadAll(c); err == nil {
		t.Error("no error for a reset")
	}
	// The client goes away: the server sees the end.
	c, srv = dial()
	_ = c.CloseWrite()
	if _, err := io.ReadAll(srv); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	for { // Until the reset, a write can work.
		if _, err := srv.Write([]byte("x")); err != nil {
			break
		}
	}
	_ = srv.Close()
}
