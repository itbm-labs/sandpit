package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// TestSandboxCPUUsage checks cpu_usage_ns: set only when the manager knows
// the CPU time.
func TestSandboxCPUUsage(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "busy", State: sandbox.StateRunning, CPUUsage: 2_500_000_000})
	mgr.add(&sandbox.Sandbox{ID: "0123456789ac", Name: "unknown", State: sandbox.StateRunning})

	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/busy", nil, &sb)
	if sb.CpuUsageNs == nil || *sb.CpuUsageNs != 2_500_000_000 {
		t.Fatalf("cpu_usage_ns %v, want %d", sb.CpuUsageNs, 2_500_000_000)
	}
	sb = api.Sandbox{}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/unknown", nil, &sb)
	if sb.CpuUsageNs != nil {
		t.Fatalf("cpu_usage_ns %d of a sandbox with no value", *sb.CpuUsageNs)
	}
}

// TestListSandboxesUsage checks the usage parameter through the real
// manager and the fake helper of pipeDriver: the list has the memory of a
// running sandbox only with usage=true.
func TestListSandboxesUsage(t *testing.T) {
	e := newRealEnv(t)
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "run"}, &op)
	e.waitOp(op)
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "stop", "start": false}, &op)
	e.waitOp(op)
	// The helper session starts after the start.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var sb api.Sandbox
		e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/run", nil, &sb)
		if sb.MemoryUsageBytes != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the running sandbox has no memory_usage_bytes")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, tc := range []struct {
		query string
		usage bool
	}{
		{"", false},
		{"?usage=false", false},
		{"?usage=true", true},
		{"?usage=true&agent=claude", true},
	} {
		var list []api.Sandbox
		e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes"+tc.query, nil, &list)
		if len(list) != 2 {
			t.Fatalf("%q: %d sandboxes, want 2", tc.query, len(list))
		}
		for _, sb := range list {
			want := tc.usage && sb.Name == "run"
			if got := sb.MemoryUsageBytes != nil; got != want {
				t.Errorf("%q: %s has memory_usage_bytes %v, want a value: %v", tc.query, sb.Name, sb.MemoryUsageBytes, want)
			} else if want && *sb.MemoryUsageBytes != pipeHelperMemory {
				t.Errorf("%q: memory_usage_bytes %d, want %d", tc.query, *sb.MemoryUsageBytes, pipeHelperMemory)
			}
			// The fake helper does not measure the CPU time.
			if sb.CpuUsageNs != nil {
				t.Errorf("%q: %s has cpu_usage_ns %d", tc.query, sb.Name, *sb.CpuUsageNs)
			}
		}
	}
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodGet, "/v1/sandboxes?usage=maybe", nil)
}

// TestFakeDaemonCPUUsage checks CPUUsage of the fake daemon: GET of a
// running sandbox and a list with usage=true have cpu_usage_ns, as in the
// daemon.
func TestFakeDaemonCPUUsage(t *testing.T) {
	fake := clienttest.New(t)
	run := fake.AddSandbox(api.Sandbox{Name: "run", Agent: "claude", State: api.SandboxStateRunning})
	fake.AddSandbox(api.Sandbox{Name: "stop", Agent: "claude", State: api.SandboxStateStopped})
	fake.Lock()
	fake.CPUUsage[run.Id] = 7_000_000
	fake.CPUUsage["stop"] = 9
	fake.Unlock()
	c, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if sb, err := c.GetSandbox(ctx, "run"); err != nil || sb.CpuUsageNs == nil || *sb.CpuUsageNs != 7_000_000 {
		t.Fatalf("GetSandbox = %+v, %v", sb, err)
	}
	if sb, err := c.GetSandbox(ctx, "stop"); err != nil || sb.CpuUsageNs != nil {
		t.Fatalf("GetSandbox of a stopped sandbox = %+v, %v", sb, err)
	}
	for _, usage := range []bool{false, true} {
		list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Usage: &usage})
		if err != nil || len(list) != 2 {
			t.Fatalf("ListSandboxes(usage %v) = %+v, %v", usage, list, err)
		}
		for _, sb := range list {
			want := usage && sb.Name == "run"
			if (sb.CpuUsageNs != nil) != want {
				t.Errorf("usage %v: %s has cpu_usage_ns %v", usage, sb.Name, sb.CpuUsageNs)
			}
		}
	}
	if got := fake.RequestsTo("GET", "/v1/sandboxes"); len(got) != 2 || got[1].Query != "usage=true" {
		t.Errorf("list requests %+v", got)
	}
}
