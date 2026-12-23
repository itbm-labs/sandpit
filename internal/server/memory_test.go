package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestSandboxMemoryUsage checks memory_usage_bytes: set only when the
// manager knows the memory.
func TestSandboxMemoryUsage(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "big", State: sandbox.StateRunning, MemoryUsage: 300 << 20})
	mgr.add(&sandbox.Sandbox{ID: "0123456789ac", Name: "unknown", State: sandbox.StateRunning})

	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/big", nil, &sb)
	if sb.MemoryUsageBytes == nil || *sb.MemoryUsageBytes != 300<<20 {
		t.Fatalf("memory_usage_bytes %v, want %d", sb.MemoryUsageBytes, 300<<20)
	}
	sb = api.Sandbox{}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/unknown", nil, &sb)
	if sb.MemoryUsageBytes != nil {
		t.Fatalf("memory_usage_bytes %d of a sandbox with no value", *sb.MemoryUsageBytes)
	}
}

// TestRealManagerMemoryUsage checks memory_usage_bytes through the real
// manager and the fake helper of pipeDriver: set while the sandbox runs,
// not set when it is stopped.
func TestRealManagerMemoryUsage(t *testing.T) {
	e := newRealEnv(t)
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "mem", "start": false}, &op)
	e.waitOp(op)
	var sb api.Sandbox
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/mem", nil, &sb)
	if sb.MemoryUsageBytes != nil {
		t.Fatalf("memory_usage_bytes %d of a stopped sandbox", *sb.MemoryUsageBytes)
	}
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes/mem/start", nil, &op)
	e.waitOp(op)
	// The helper session starts after the start.
	deadline := time.Now().Add(10 * time.Second)
	for {
		sb = api.Sandbox{}
		e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/mem", nil, &sb)
		if sb.MemoryUsageBytes != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sb.MemoryUsageBytes == nil || *sb.MemoryUsageBytes != pipeHelperMemory {
		t.Fatalf("memory_usage_bytes %v, want %d", sb.MemoryUsageBytes, pipeHelperMemory)
	}
}
