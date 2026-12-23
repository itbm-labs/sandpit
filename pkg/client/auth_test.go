package client

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// testToken has the form of a token of the daemon. It is not a real token.
const testToken = "sandpit_abcdefghijklmnop_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"

// checkTokenOnAllKinds sends the three kinds of request through c: an API
// call, the event stream (SSE) and the WebSockets of attach and SSH. Each
// request must have the token in the Authorization header, and no URL may
// have the token.
func checkTokenOnAllKinds(t *testing.T, c *Client, srv *clienttest.Server, token string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := c.SystemInfo(ctx); err != nil {
		t.Fatalf("system info: %v", err)
	}
	s, err := c.Events(ctx, EventFilter{NoReconnect: true})
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	s.Close()
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	cmd := []string{"echo", "over", "the", "transport"}
	x, err := c.CreateExec(ctx, "box", api.ExecCreate{Cmd: &cmd})
	if err != nil {
		t.Fatalf("create exec: %v", err)
	}
	var out bytes.Buffer
	sess, err := c.Attach(ctx, x.Id, AttachOptions{Stdout: &out})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if code, err := sess.Wait(); err != nil || code != 0 || out.String() != "over the transport\n" {
		t.Fatalf("attach: code %d, %v, output %q", code, err, out.String())
	}

	// The SSH WebSocket of a sandbox. Only the request and its header
	// matter here, so the test ignores the result of the dial.
	if conn, err := c.DialSSH(ctx, "box"); err == nil {
		conn.Close()
	}

	want := "Bearer " + token
	for _, rq := range []struct{ method, path string }{
		{"GET", "/v1/system/info"},
		{"GET", "/v1/events"},
		{"POST", "/v1/sandboxes/box/exec"},
		{"GET", "/v1/execs/" + x.Id + "/attach"},
		{"GET", "/v1/sandboxes/box/ssh/connect"},
	} {
		reqs := srv.RequestsTo(rq.method, rq.path)
		if len(reqs) == 0 {
			t.Errorf("no request %s %s", rq.method, rq.path)
			continue
		}
		for _, r := range reqs {
			if got := r.Header.Get("Authorization"); got != want {
				t.Errorf("%s %s: Authorization %q, want the token", rq.method, rq.path, got)
			}
		}
	}
	srv.Lock()
	defer srv.Unlock()
	for _, r := range srv.Requests {
		if strings.Contains(r.Path, token) || strings.Contains(r.Query, token) {
			t.Errorf("the URL of %s %s has the token", r.Method, r.Path)
		}
	}
}

// The token goes in the header of the API calls, the event stream and the
// WebSocket upgrade, on the local socket too.
func TestWithTokenAllRequestKinds(t *testing.T) {
	srv := clienttest.New(t)
	c, err := New(srv.Host(), WithToken(testToken))
	if err != nil {
		t.Fatal(err)
	}
	checkTokenOnAllKinds(t, c, srv, testToken)

	// With no token, the client sends no Authorization header.
	srv2 := clienttest.New(t)
	c2, err := New(srv2.Host())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := srv2.RequestsTo("GET", "/v1/system/health")[0].Header.Get("Authorization"); got != "" {
		t.Errorf("Authorization with no token: %q", got)
	}
}

func TestWithTokenRefusesBadValues(t *testing.T) {
	srv := clienttest.New(t)
	for _, tok := range []string{"sandpit_a b", "sandpit_x\r\nX-Evil: 1", "sandpit_\x00", "sandpit_é", strings.Repeat("a", maxTokenLength+1)} {
		_, err := New(srv.Host(), WithToken(tok))
		if err == nil {
			t.Errorf("token %q: no error", tok)
			continue
		}
		if strings.Contains(err.Error(), tok) || strings.Contains(err.Error(), "sandpit_") {
			t.Errorf("the error has the token: %v", err)
		}
	}
	// An empty token sends no token.
	if _, err := New(srv.Host(), WithToken("")); err != nil {
		t.Errorf("empty token: %v", err)
	}
}

// roundTripFunc is an http.RoundTripper for tests.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The token goes only to the daemon: a request to another host, for
// example after a redirect, gets no token. The HTTP client of the caller
// does not change.
func TestTokenOnlyForTheDaemon(t *testing.T) {
	var got []string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.URL.Host+" "+r.Header.Get("Authorization"))
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: http.NoBody, Request: r}, nil
	})
	mine := &http.Client{Transport: rt}
	c, err := New("unix:///nonexistent.sock", WithHTTPClient(mine), WithToken(testToken))
	if err != nil {
		t.Fatal(err)
	}
	if mine.Transport == nil || c.HTTPClient() == mine {
		t.Fatal("New changed the HTTP client of the caller")
	}
	for _, u := range []string{c.BaseURL() + "/v1/system/health", "http://elsewhere.example/v1/system/health"} {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		resp, err := c.HTTPClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if req.Header.Get("Authorization") != "" {
			t.Error("the transport changed the request of the caller")
		}
	}
	if len(got) != 2 || got[0] != "sandpitd Bearer "+testToken || got[1] != "elsewhere.example " {
		t.Errorf("requests = %q", got)
	}
	// A request that has its own Authorization header keeps it.
	got = nil
	req, _ := http.NewRequest(http.MethodGet, c.BaseURL()+"/v1/system/health", nil)
	req.Header.Set("Authorization", "Bearer other")
	resp, err := c.HTTPClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(got) != 1 || got[0] != "sandpitd Bearer other" {
		t.Errorf("requests = %q", got)
	}
}
