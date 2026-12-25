package client_test

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

func TestDialPort(t *testing.T) {
	const token = "spt_0123456789abcdef0123456789abcdef"
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = io.Copy(c, c)
	}()
	srv := clienttest.New(t)
	srv.AddSandbox(api.Sandbox{Name: "web", State: api.SandboxStateRunning})
	srv.AddSandbox(api.Sandbox{Name: "off", State: api.SandboxStateStopped})
	srv.Lock()
	srv.PortDial = func(_ string, port int) (clienttest.PortStream, error) {
		if port != 3000 {
			return nil, errors.New("closed")
		}
		c, err := net.Dial("tcp4", ln.Addr().String())
		if err != nil {
			return nil, err
		}
		return c.(*net.TCPConn), nil
	}
	srv.Unlock()
	c, err := client.New(srv.Host(), client.WithToken(token))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := c.CheckPortConnect(ctx, "web"); err != nil {
		t.Error(err)
	}
	conn, err := c.DialPort(ctx, "web", 3000)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(conn); err != nil || string(b) != "hello" {
		t.Errorf("read %q, %v", b, err)
	}

	for _, r := range srv.RequestsTo("GET", "/v1/sandboxes/web/guest-ports/3000/connect") {
		if r.Header.Get("Authorization") != "Bearer "+token || strings.Contains(r.Query, token) {
			t.Errorf("request %+v: the token must be in the header only", r)
		}
	}

	var e *client.Error
	if _, err := c.DialPort(ctx, "web", 81); !errors.As(err, &e) || e.Code != client.CodeConflict || e.Reason != client.ReasonPortClosed {
		t.Errorf("closed port: %#v", err)
	}
	if err := c.CheckPortConnect(ctx, "off"); !errors.As(err, &e) || e.Code != client.CodeConflict {
		t.Errorf("stopped sandbox: %v", err)
	}
	for _, port := range []int{0, -1, 65536} {
		if _, err := c.DialPort(ctx, "web", port); err == nil {
			t.Errorf("port %d: no error", port)
		}
	}
	srv.Lock()
	srv.NoPortConnect = true
	srv.Unlock()
	if err := c.CheckPortConnect(ctx, "web"); !client.IsOldDaemon(err) {
		t.Errorf("old daemon: %v", err)
	}
	if _, err := c.DialPort(ctx, "web", 3000); !client.IsOldDaemon(err) {
		t.Errorf("old daemon: %v", err)
	}
}
