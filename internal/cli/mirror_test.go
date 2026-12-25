package cli

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestMirrorCommands checks the registry mirror in df, system info,
// doctor and reset.
func TestMirrorCommands(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	h.srv.Lock()
	h.srv.MirrorBytes = 3 << 20
	h.srv.Unlock()

	h.mustRun(0, "df")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[2], "mirror") || !strings.Contains(lines[2], "3.0 MiB") ||
		!strings.HasPrefix(lines[3], "total") || !strings.Contains(lines[3], "3.0 GiB") {
		t.Errorf("df = %q", h.out())
	}

	h.mustRun(0, "system", "info")
	if !strings.Contains(h.out(), "Registry mirror:   on at http://registry.sandpit.internal:5000; cache 3.0 MiB of 20.0 GiB; host credentials on") {
		t.Errorf("info has no mirror line:\n%s", h.out())
	}

	h.mustRun(0, "doctor")
	if !strings.Contains(h.out(), "ok    mirror           on at http://registry.sandpit.internal:5000; cache 3.0 MiB of 20.0 GiB; uses the registry credentials of the host\n") {
		t.Errorf("doctor has no mirror line:\n%s", h.out())
	}

	h.mustRun(0, "reset", "-f")
	if !strings.Contains(h.errs(), "Removed 0 sandboxes. The policy is reset. The cache of the registry mirror is empty (3.0 MiB removed).") {
		t.Errorf("reset stderr = %q", h.errs())
	}
	if n := h.srv.MirrorClears(); n != 1 {
		t.Errorf("reset cleared the mirror %d times, want 1", n)
	}
	h.mustRun(0, "df")
	if !strings.Contains(h.out(), "mirror") || !strings.Contains(h.out(), "0 B") {
		t.Errorf("df after reset = %q", h.out())
	}

	// A mirror that is off, with no cache and no host credentials.
	h.srv.Lock()
	h.srv.Info.Mirror = &api.MirrorInfo{Url: "http://registry.sandpit.internal:5000", Bytes: 1 << 10}
	h.srv.Unlock()
	h.mustRun(0, "system", "info")
	if !strings.Contains(h.out(), "Registry mirror:   off; no cache; host credentials off") {
		t.Errorf("info has no mirror line:\n%s", h.out())
	}
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"info  mirror           off; no cache; uses no registry credentials\n",
		"Hint: Turn it on: sandpit settings set mirror.enabled true.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor has no %q:\n%s", want, h.out())
		}
	}
	h.srv.Lock()
	h.srv.Info.Mirror = &api.MirrorInfo{Enabled: true, Url: "http://registry.sandpit.internal:5000", HostCredentials: true}
	h.srv.Unlock()
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"info  mirror           on at http://registry.sandpit.internal:5000; no cache; uses the registry credentials of the host\n",
		"Hint: The mirror gets each image from the registry again.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor has no %q:\n%s", want, h.out())
		}
	}

	// A daemon with no mirror.
	h.srv.Lock()
	h.srv.Info.Mirror = nil
	h.srv.NoMirror = true
	h.srv.Unlock()
	h.mustRun(0, "df")
	if strings.Contains(h.out(), "mirror") {
		t.Errorf("df with no mirror = %q", h.out())
	}
	h.mustRun(0, "system", "info")
	if !strings.Contains(h.out(), "Registry mirror:   not available") {
		t.Errorf("info has no mirror line:\n%s", h.out())
	}
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"warn  mirror           not available\n",
		"Hint: Sandboxes pull images from the registries themselves. Look for the cause in the daemon log (sandpit daemon logs), then restart the daemon.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor has no %q:\n%s", want, h.out())
		}
	}
	h.mustRun(0, "reset", "-f")
	if !strings.Contains(h.errs(), "Removed 0 sandboxes. The policy is reset.\n") || strings.Contains(h.errs(), "mirror") {
		t.Errorf("reset with no mirror: stderr = %q", h.errs())
	}
	if n := h.srv.MirrorClears(); n != 1 {
		t.Errorf("mirror clears = %d, want 1", n)
	}
}

// TestClearMirrorOldDaemon checks that reset accepts a daemon that does
// not have the call that empties the mirror, and reports other errors.
func TestClearMirrorOldDaemon(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		ok     bool
		err    bool
	}{
		{name: "not found", status: http.StatusNotFound, body: "404 page not found"},
		{name: "method", status: http.StatusMethodNotAllowed},
		{name: "not implemented", status: http.StatusNotImplemented, body: `{"code":"not_implemented","message":"The registry mirror comes in a later version."}`},
		{name: "unavailable", status: http.StatusServiceUnavailable, body: `{"code":"unavailable","message":"the registry mirror is not available"}`},
		{name: "internal", status: http.StatusInternalServerError, body: `{"code":"internal","message":"disk error"}`, err: true},
		{name: "cleared", status: http.StatusOK, body: `{"freed_bytes":42}`, ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := rawDaemon(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete || r.URL.Path != "/v1/system/mirror" {
					http.NotFound(w, r)
					return
				}
				if strings.HasPrefix(tc.body, "{") {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			freed, ok, err := clearMirror(context.Background(), c)
			if (err != nil) != tc.err || ok != tc.ok {
				t.Fatalf("clearMirror = %d, %v, %v", freed, ok, err)
			}
			if tc.ok && freed != 42 {
				t.Errorf("freed = %d, want 42", freed)
			}
		})
	}
}

// rawDaemon serves h on a Unix socket and returns a client for it.
func rawDaemon(t *testing.T, h http.HandlerFunc) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	c, err := client.New("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
