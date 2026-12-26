package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/tokens"
)

// TestWebSocketPings checks that the daemon sends pings on each quiet
// WebSocket of the HTTP listener, so that a network such as a Cloudflare
// tunnel keeps it open. The other transports get no ping, because an older
// client answers it, and a slow upload of such a client would then fail.
func TestWebSocketPings(t *testing.T) {
	th := newTokenHarness(t)
	th.srv.pingInterval = 20 * time.Millisecond
	_, value := th.token("laptop", tokens.ScopeAdmin)

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()

	for _, tc := range []struct {
		name, path string
		setup      func()
	}{
		{"attach", "/v1/execs/0123456789ab.000000000001/attach", func() {
			mgr := th.withFakeManager()
			addAttachExec(mgr, nil)
			// One guest serves one attach.
			mgr.attach = func(string) (net.Conn, error) {
				a, b := net.Pipe()
				go newFakeGuest().serve(b)
				return a, nil
			}
		}},
		{"ssh", "/v1/sandboxes/box/ssh/connect", func() { th.withSSHManager() }},
		{"display", "/v1/sandboxes/box/display/connect", func() { th.withDisplayManager() }},
		{"port", "/v1/sandboxes/box/guest-ports/80/connect", func() {
			th.srv.mgr = &fakePortManager{fakeManager: newFakeManager(), addr: ln.Addr().String()}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup()
			// dial opens the WebSocket on srv and reads it until the test
			// ends, because a client answers a ping only while it reads.
			dial := func(srv *httptest.Server, token string) *atomic.Int64 {
				t.Helper()
				pings := &atomic.Int64{}
				hdr := http.Header{}
				if token != "" {
					hdr.Set("Authorization", "Bearer "+token)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+tc.path, &websocket.DialOptions{
					HTTPHeader:     hdr,
					OnPingReceived: func(context.Context, []byte) bool { pings.Add(1); return true },
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ws.CloseNow() })
				go func() {
					for {
						if _, _, err := ws.Read(context.Background()); err != nil {
							return
						}
					}
				}()
				return pings
			}
			local := dial(th.ts, "")
			ssh := dial(th.ssh, value)
			remote := dial(th.http, value)
			for deadline := time.Now().Add(10 * time.Second); remote.Load() < 3; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("%d pings on the HTTP listener, want 3 or more", remote.Load())
				}
			}
			if l, s := local.Load(), ssh.Load(); l != 0 || s != 0 {
				t.Errorf("%d pings on the local socket and %d on the remote socket, want none", l, s)
			}
		})
	}
}
