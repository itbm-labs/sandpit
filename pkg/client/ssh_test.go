package client

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestSandboxSSHShape checks the request of SandboxSSH.
func TestSandboxSSHShape(t *testing.T) {
	runShapes(t, []shapeCase{
		{
			name: "SandboxSSH", method: http.MethodGet, path: "/v1/sandboxes/sb1/ssh",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.SandboxSSH(ctx, "sb1") },
			status: http.StatusOK,
			answer: api.SSHEndpoint{Sandbox: "sb1", User: "agent", Users: []string{"agent", "root"}, Running: true,
				HostKey: "ssh-ed25519 AAAA", HostKeyFingerprint: "SHA256:abc"},
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.SSHEndpoint](t, v); got.HostKeyFingerprint != "SHA256:abc" || len(got.Users) != 2 {
					t.Errorf("endpoint %+v", got)
				}
			},
		},
	})
}

// sshServer is an httptest server on a Unix socket that answers the SSH
// connect route. It sends each binary message back.
type sshServer struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (s *sshServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.reqs = append(s.reqs, r.Clone(context.Background()))
	s.mu.Unlock()
	switch r.URL.Path {
	case "/v1/sandboxes/stopped/ssh/connect":
		writeTestJSON(w, http.StatusConflict, api.Error{Code: CodeConflict, Message: "the sandbox stopped is not running"})
		return
	case "/v1/sandboxes/old/ssh/connect":
		writeTestJSON(w, http.StatusServiceUnavailable, api.Error{Code: CodeUnavailable, Message: "the guest agent has no SSH server", Hint: ptr("Stop and start the sandbox.")})
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(-1)
	ctx := context.Background()
	for {
		typ, msg, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if string(msg) == "send text" {
			_ = conn.Write(ctx, websocket.MessageText, []byte("text"))
			continue
		}
		if err := conn.Write(ctx, typ, msg); err != nil {
			return
		}
	}
}

func (s *sshServer) requests() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*http.Request(nil), s.reqs...)
}

// newSSHServer starts an sshServer and returns a client for it.
func newSSHServer(t *testing.T) (*Client, *sshServer) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	h := &sshServer{}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	c, err := New("unix://"+sock, WithUserAgent("sandpit-test/1"))
	if err != nil {
		t.Fatal(err)
	}
	return c, h
}

// TestDialSSH checks the WebSocket dial of DialSSH: the path, the
// headers, binary messages both ways, and that the end of the dial
// context does not close the connection.
func TestDialSSH(t *testing.T) {
	c, srv := newSSHServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	conn, err := c.DialSSH(ctx, "sb1")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// A message that is larger than the default read limit of 32 KiB, as
	// an SSH packet can be.
	big := strings.Repeat("x", 40<<10)
	for _, msg := range []string{"SSH-2.0-test\r\n", big} {
		if _, err := conn.Write([]byte(msg)); err != nil {
			t.Fatalf("write after the end of the dial context: %v", err)
		}
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(conn, got); err != nil {
			t.Fatalf("read after the end of the dial context: %v", err)
		}
		if string(got) != msg {
			t.Fatalf("read %d bytes that differ from the %d bytes sent", len(got), len(msg))
		}
	}
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Method != http.MethodGet || r.URL.Path != "/v1/sandboxes/sb1/ssh/connect" {
		t.Errorf("request %s %s", r.Method, r.URL.Path)
	}
	if ua := r.Header.Get("User-Agent"); ua != "sandpit-test/1" {
		t.Errorf("User-Agent %q", ua)
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		t.Errorf("Upgrade %q", r.Header.Get("Upgrade"))
	}

	// A text message is not SSH data: the read fails.
	if _, err := conn.Write([]byte("send text")); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 16)); err == nil {
		t.Error("no error for a text message")
	}
}

// TestDialSSHErrors checks that a refused dial gives the *Error of the
// daemon.
func TestDialSSHErrors(t *testing.T) {
	c, _ := newSSHServer(t)
	ctx := context.Background()
	_, err := c.DialSSH(ctx, "stopped")
	var e *Error
	if !IsConflict(err) || !errors.As(err, &e) || e.Status != http.StatusConflict || !strings.Contains(e.Message, "not running") {
		t.Errorf("stopped sandbox: %#v", err)
	}
	_, err = c.DialSSH(ctx, "old")
	if !errors.As(err, &e) || e.Code != CodeUnavailable || e.Hint != "Stop and start the sandbox." {
		t.Errorf("old guest agent: %#v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.DialSSH(cctx, "sb1"); err == nil {
		t.Error("no error for a cancelled context")
	}
}
