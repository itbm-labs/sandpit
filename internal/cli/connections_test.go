package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestPolicyConnections(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "policy", "connections")
	if h.out() != "" || !strings.Contains(h.errs(), "No connections are open.") {
		t.Errorf("no connections: stdout %q, stderr %q", h.out(), h.errs())
	}

	start := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	h.srv.Lock()
	h.srv.Connections = []api.NetworkConnection{
		{StartedAt: start, Sandbox: "box", Host: "db.example", Port: 5432, PathType: api.PathTypeTcp, RuleId: "r-1", BytesSent: 2048, BytesReceived: 5 << 20, DurationMs: 3723400},
		{StartedAt: start, Sandbox: "other", Host: "api.example\x1b[2J", Port: 443, PathType: api.PathTypeIntercepted, RuleId: "r-2", DurationMs: 850,
			Method: ptr("POST"), Path: ptr("/v1/messages\n")},
	}
	h.srv.Unlock()
	h.mustRun(0, "policy", "connections")
	out := h.out()
	for _, want := range []string{"RECEIVED", "db.example", "5432", "1h2m3s", "2.0 KiB", "5.0 MiB", "850ms", `api.example\x1b[2J`, "POST /v1/messages"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	if strings.Contains(out, "\x1b") || strings.Count(out, "\n") != 3 {
		t.Errorf("output %q", out)
	}

	h.mustRun(0, "--format", "json", "policy", "connections", "--sandbox", "box")
	var list []api.NetworkConnection
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 1 || list[0].Host != "db.example" {
		t.Fatalf("json = %q (%v)", h.out(), err)
	}
	// An empty list is an empty array for scripts.
	h.mustRun(0, "--format", "json", "policy", "connections", "--sandbox", "none")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("empty json = %q", h.out())
	}
	const warning = "no sandbox has the name none. List the sandboxes: sandpit ls"
	if !strings.Contains(h.errs(), warning) {
		t.Errorf("a sandbox that does not exist, json: stderr %q", h.errs())
	}
	h.mustRun(0, "policy", "connections", "--sandbox", "none")
	if !strings.Contains(h.errs(), warning) {
		t.Errorf("a sandbox that does not exist: stderr %q", h.errs())
	}
	h.srv.AddSandbox(api.Sandbox{Name: "quiet", Agent: "claude"})
	h.mustRun(0, "policy", "connections", "--sandbox", "quiet")
	if strings.Contains(h.errs(), "no sandbox has the name") || !strings.Contains(h.errs(), "No connections are open.") {
		t.Errorf("a sandbox with no connections: stderr %q", h.errs())
	}
}

func TestPolicyConnectionsMany(t *testing.T) {
	h := newHarness(t)
	c := api.NetworkConnection{Sandbox: "box", Host: "db.example", Port: 1, PathType: api.PathTypeTcp}
	h.srv.Lock()
	for range maxConnections {
		h.srv.Connections = append(h.srv.Connections, c)
	}
	h.srv.Unlock()
	h.mustRun(0, "policy", "connections")
	if n := strings.Count(h.errs(), "Sandbox box has more than 999 connections."); n != 1 {
		t.Errorf("stderr %q", h.errs())
	}
}

func TestOpenTime(t *testing.T) {
	for ms, want := range map[int64]string{-5: "0s", 0: "0s", 12: "12ms", 1499: "1s", 1500: "2s", 3600000: "1h0m0s"} {
		if got := openTime(ms); got != want {
			t.Errorf("openTime(%d) = %q, want %q", ms, got, want)
		}
	}
}

// An older daemon does not have the call.
func TestPolicyConnectionsOldDaemon(t *testing.T) {
	h := newHarness(t)
	shutdownServer(t, noSocket(t, h), http.StatusNotFound)
	if code := h.run("policy", "connections"); code != 125 || !strings.Contains(h.errs(), "older than this CLI") || !strings.Contains(h.errs(), "sandpit policy log") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
}
