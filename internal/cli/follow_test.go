package cli

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// holdPath puts a proxy between the CLI of h and its fake daemon. The proxy
// never answers a request to path. The channel gets a value when such a
// request arrives.
func holdPath(t *testing.T, h *harness, path string) <-chan struct{} {
	t.Helper()
	dir, err := os.MkdirTemp("", "hold")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "sandpit"})
	rp.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", h.srv.Socket)
	}}
	rp.FlushInterval = -1
	held := make(chan struct{}, 8)
	hs := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == path {
				held <- struct{}{}
				<-r.Context().Done()
				return
			}
			rp.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { _ = hs.Close() })
	h.env["SANDPIT_HOST"] = "unix://" + sock
	return held
}

// Ctrl-C is the usual end of a command that follows a stream, also before
// the stream is open and while the command reads the history.
func TestFollowInterruptBeforeStream(t *testing.T) {
	for _, tc := range []struct{ path, cmd string }{
		{"/v1/events", "system events"},
		{"/v1/events", "system events --format ocsf"},
		{"/v1/events", "approvals -f"},
		{"/v1/approvals", "approvals -f"},
		{"/v1/events", "policy log -f"},
		{"/v1/policy/log", "policy log -f"},
		{"/v1/events", "policy log -f --format ocsf"},
		{"/v1/policy/log/ocsf", "policy log -f --format ocsf"},
	} {
		t.Run(tc.cmd+" "+tc.path, func(t *testing.T) {
			h := newHarness(t)
			held := holdPath(t, h, tc.path)
			done := make(chan int, 1)
			go func() { done <- h.run(strings.Fields(tc.cmd)...) }()
			select {
			case <-held:
			case code := <-done:
				t.Fatalf("exit %d before the request, stderr %q", code, h.errs())
			case <-time.After(10 * time.Second):
				t.Fatal("no request to " + tc.path)
			}
			if !h.signal(os.Interrupt) {
				t.Fatal("the command does not wait for SIGINT")
			}
			select {
			case code := <-done:
				if code != 0 || h.errs() != "" {
					t.Errorf("exit %d, stderr %q", code, h.errs())
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the command does not stop at SIGINT")
			}
		})
	}
}
