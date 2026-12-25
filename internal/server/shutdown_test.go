package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// TestShutdownDaemon checks that the endpoint answers 202 with the status
// stopping, sends the answer before it stops the daemon, and calls the
// Shutdown function one time for each request.
func TestShutdownDaemon(t *testing.T) {
	var calls atomic.Int32
	// answered closes when the client has the answer. The Shutdown
	// function waits for it: an answer that comes only after the end of
	// the handler makes the wait time out.
	answered := make(chan struct{})
	var beforeAnswer atomic.Bool
	h := newHarness(t, func(o *Options) {
		o.Shutdown = func() {
			if calls.Add(1) == 1 {
				select {
				case <-answered:
				case <-time.After(5 * time.Second):
					beforeAnswer.Store(true)
				}
			}
		}
	})

	req, err := http.NewRequest("POST", h.ts.URL+"/v1/system/shutdown", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "k1")
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var res api.ShutdownResult
	err = json.NewDecoder(resp.Body).Decode(&res)
	close(answered)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusAccepted || res.Status != api.ShutdownResultStatusStopping {
		t.Fatalf("shutdown: status %d, %+v, %v", resp.StatusCode, res, err)
	}
	if beforeAnswer.Load() {
		t.Error("the server stopped the daemon before the client had the answer")
	}
	if n := waitCalls(&calls, 1); n != 1 {
		t.Errorf("%d Shutdown calls, want 1", n)
	}
	if !strings.Contains(h.logs.String(), "daemon shutdown requested over the API") {
		t.Errorf("the log does not name the API as the cause:\n%s", h.logs.String())
	}

	// The same key gives the first answer again and does not call
	// Shutdown again. Another key calls it again; the function of the
	// daemon stops the daemon one time.
	h.expect(http.StatusAccepted, "POST", "/v1/system/shutdown", nil, &res, "Idempotency-Key", "k1")
	if n := waitCalls(&calls, 1); n != 1 {
		t.Errorf("%d Shutdown calls after a repeated key, want 1", n)
	}
	h.expect(http.StatusAccepted, "POST", "/v1/system/shutdown", nil, &res, "Idempotency-Key", "k2")
	if n := waitCalls(&calls, 2); n != 2 {
		t.Errorf("%d Shutdown calls after a new key, want 2", n)
	}

	// The SDK call.
	if err := serveLocal(t, h).ShutdownDaemon(context.Background()); err != nil {
		t.Fatalf("SDK: %v", err)
	}
	if n := waitCalls(&calls, 3); n != 3 {
		t.Errorf("%d Shutdown calls after the SDK call, want 3", n)
	}
}

// waitCalls waits until calls is at least want, for at most 30 seconds,
// and returns the count. The server calls Shutdown after it sends the
// answer, so the client can have the answer before the call.
func waitCalls(calls *atomic.Int32, want int32) int32 {
	deadline := time.Now().Add(30 * time.Second)
	for {
		n := calls.Load()
		if n >= want || time.Now().After(deadline) {
			return n
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A server with no Shutdown function cannot stop the daemon.
func TestShutdownDaemonUnavailable(t *testing.T) {
	h := newHarness(t)
	e := h.expectError(http.StatusServiceUnavailable, "unavailable", "POST", "/v1/system/shutdown", nil, "Idempotency-Key", "k1")
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit daemon stop") {
		t.Errorf("error %+v", e)
	}
}

// The fake daemon answers as the daemon does, then stops: a client cannot
// connect after the call.
func TestShutdownFakeDaemon(t *testing.T) {
	fake := clienttest.New(t)
	c, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := c.ShutdownDaemon(ctx); err != nil {
		t.Fatalf("ShutdownDaemon: %v", err)
	}
	if n := len(fake.RequestsTo("POST", "/v1/system/shutdown")); n != 1 {
		t.Errorf("%d shutdown requests, want 1", n)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := c.Health(ctx)
		if errors.Is(err, client.ErrUnreachable) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fake daemon still answers after the shutdown call: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// A second call to the stopped daemon fails at once with
	// ErrUnreachable.
	if err := c.ShutdownDaemon(ctx); !errors.Is(err, client.ErrUnreachable) {
		t.Errorf("second ShutdownDaemon: %v, want ErrUnreachable", err)
	}
}

// TestSystemInfoUser checks the user and the API address in the system
// information.
func TestSystemInfoUser(t *testing.T) {
	h := newHarness(t)
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.ApiAddress == nil || *info.ApiAddress != apiAddress(h.paths.Socket()) {
		t.Errorf("api_address %v, want %q", info.ApiAddress, apiAddress(h.paths.Socket()))
	}
	if runtime.GOOS == "windows" {
		if info.Uid != nil || info.UserSid == nil || !strings.HasPrefix(*info.UserSid, "S-1-") {
			t.Errorf("uid %v, user_sid %v", info.Uid, info.UserSid)
		}
		return
	}
	if info.Uid == nil || *info.Uid != os.Getuid() || info.UserSid != nil {
		t.Errorf("uid %v, user_sid %v", info.Uid, info.UserSid)
	}
	if !strings.HasPrefix(*info.ApiAddress, "unix:///") {
		t.Errorf("api_address %q", *info.ApiAddress)
	}
}

func TestAPIAddress(t *testing.T) {
	for _, tc := range []struct{ socket, want string }{
		{"/run/user/1000/sandpit/sandpitd.sock", "unix:///run/user/1000/sandpit/sandpitd.sock"},
		{`\\.\pipe\sandpitd-S-1-5-21-1-2-3-1001-0123abcd`, "npipe:////./pipe/sandpitd-S-1-5-21-1-2-3-1001-0123abcd"},
		{`\\.\PIPE\x`, "npipe:////./pipe/x"},
	} {
		if got := apiAddress(tc.socket); got != tc.want {
			t.Errorf("apiAddress(%q) = %q, want %q", tc.socket, got, tc.want)
		}
		// The client reads the address as a host.
		if strings.HasPrefix(tc.want, "unix://") {
			if s, err := client.SocketPath(tc.want); err != nil || s != tc.socket {
				t.Errorf("SocketPath(%q) = %q, %v", tc.want, s, err)
			}
		}
	}
}
