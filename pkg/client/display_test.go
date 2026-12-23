package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestSandboxDisplayShape checks the request of SandboxDisplay.
func TestSandboxDisplayShape(t *testing.T) {
	runShapes(t, []shapeCase{
		{
			name: "SandboxDisplay", method: http.MethodGet, path: "/v1/sandboxes/sb1/display",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.SandboxDisplay(ctx, "sb1") },
			status: http.StatusOK,
			answer: api.SandboxDisplay{Sandbox: "sb1", Enabled: true, Width: ptr(1280), Height: ptr(800),
				State: api.SandboxDisplayStateReady, Viewers: 2, Server: ptr("Xvnc")},
			check: func(t *testing.T, v any) {
				got := decodeAs[api.SandboxDisplay](t, v)
				if !got.Enabled || got.State != api.SandboxDisplayStateReady || got.Viewers != 2 || got.Width == nil || *got.Width != 1280 {
					t.Errorf("display %+v", got)
				}
			},
		},
	})
}

// TestDialDisplay checks the WebSocket dial of DialDisplay: the path, the
// headers, and binary messages both ways after the end of the dial
// context.
func TestDialDisplay(t *testing.T) {
	c, srv := newSSHServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	conn, err := c.DialDisplay(ctx, "sb1")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// A framebuffer update is often larger than the default read limit
	// of 32 KiB.
	for _, msg := range []string{"RFB 003.008\n", strings.Repeat("p", 200<<10)} {
		if _, err := conn.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(conn, got); err != nil {
			t.Fatal(err)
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
	if r.Method != http.MethodGet || r.URL.Path != "/v1/sandboxes/sb1/display/connect" {
		t.Errorf("request %s %s", r.Method, r.URL.Path)
	}
	if ua := r.Header.Get("User-Agent"); ua != "sandpit-test/1" {
		t.Errorf("User-Agent %q", ua)
	}
}

// TestDialDisplayErrors checks that a refused dial gives the *Error of
// the daemon, with the reason.
func TestDialDisplayErrors(t *testing.T) {
	cases := []struct {
		status       int
		code, reason string
	}{
		{http.StatusConflict, CodeConflict, ReasonDisplayOff},
		{http.StatusTooManyRequests, CodeTooManyRequests, ""},
		{http.StatusForbidden, CodeForbidden, ReasonOrgLocked},
	}
	for _, tc := range cases {
		c, _ := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
			e := api.Error{Code: tc.code, Message: "refused"}
			if tc.reason != "" {
				e.Reason = ptr(tc.reason)
			}
			writeTestJSON(w, tc.status, e)
		})
		_, err := c.DialDisplay(context.Background(), "sb1")
		var e *Error
		if !errors.As(err, &e) || e.Status != tc.status || e.Code != tc.code || e.Reason != tc.reason {
			t.Errorf("%s: %#v", tc.code, err)
		}
	}
}
