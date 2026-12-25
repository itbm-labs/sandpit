package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/tokens"
)

// profileText checks that b is a profile of pprof, a protocol buffer in
// gzip, and returns its bytes. The names of the functions are in them.
func profileText(t *testing.T, b []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("not a profile (%d bytes): %v", len(b), err)
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGetDaemonProfile(t *testing.T) {
	th := newTokenHarness(t)
	get := func(query string) answer {
		return th.send(TransportLocal, "GET", "/v1/system/profile"+query, "", nil)
	}
	for query, want := range map[string]string{
		"?kind=cpu&seconds=1":        "samples",
		"?kind=heap":                 "inuse_space",
		"?kind=goroutine":            "GetDaemonProfile",
		"?kind=goroutine&seconds=-1": "goroutine", // seconds is only for cpu
	} {
		a := get(query)
		if a.status != http.StatusOK || a.header.Get("Content-Type") != "application/octet-stream" {
			t.Fatalf("%s: %d %s %s", query, a.status, a.header.Get("Content-Type"), a.body)
		}
		if text := profileText(t, a.body); !strings.Contains(text, want) {
			t.Errorf("%s: the profile has no %q", query, want)
		}
	}
	for query, want := range map[string]string{
		"?kind=block":            "kind must be cpu, heap or goroutine",
		"?seconds=0":             "seconds must be 1 to 120",
		"?kind=cpu&seconds=121":  "seconds must be 1 to 120",
		"?kind=cpu&seconds=-1":   "seconds must be 1 to 120",
		"?kind=cpu&seconds=many": "seconds",
	} {
		if a := get(query); a.status != http.StatusBadRequest || !strings.Contains(string(a.body), want) {
			t.Errorf("%s: %d %s, want 400 with %q", query, a.status, a.body, want)
		}
	}
}

// TestGetDaemonProfileLocalOnly checks that no remote client gets a profile,
// and that it needs the admin scope.
func TestGetDaemonProfileLocalOnly(t *testing.T) {
	th := newTokenHarness(t)
	_, admin := th.token("admin", tokens.ScopeAdmin)
	_, run := th.token("run", tokens.ScopeRun)
	const path = "/v1/system/profile?kind=heap"
	for _, tr := range []string{TransportSSH, TransportTLS} {
		a := th.send(tr, "GET", path, admin, nil)
		if a.status != http.StatusForbidden || !strings.Contains(string(a.body), "only on its local socket") {
			t.Errorf("%s: %d %s", tr, a.status, a.body)
		}
	}
	if a := th.send(TransportLocal, "GET", path, run, nil); a.status != http.StatusForbidden || !strings.Contains(string(a.body), "insufficient_scope") {
		t.Errorf("run scope: %d %s", a.status, a.body)
	}
	if a := th.send(TransportLocal, "GET", path, admin, nil); a.status != http.StatusOK {
		t.Errorf("admin scope: %d %s", a.status, a.body)
	}
}

// TestGetDaemonProfileOneCPU checks that a second CPU profile gives a
// conflict, and that a client that goes away ends its profile.
func TestGetDaemonProfileOneCPU(t *testing.T) {
	h := newHarness(t)
	url := h.ts.URL + "/v1/system/profile?kind=cpu&seconds="
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url+"120", nil)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		for {
			resp, err := h.ts.Client().Do(req)
			if err != nil {
				ended <- err
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusConflict {
				ended <- nil
				return
			}
			// A request of status was first.
		}
	}()
	status := func() int {
		resp, err := h.ts.Client().Get(url + "1")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	wait := func(what string, want int) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			got := status()
			if got == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: status %d, want %d", what, got, want)
			}
		}
	}
	wait("during the first profile", http.StatusConflict)
	cancel()
	if err := <-ended; err == nil {
		t.Error("the first request had an answer")
	}
	wait("after the client went away", http.StatusOK)
}
