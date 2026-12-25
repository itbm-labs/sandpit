package sandbox

import (
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// TestGuestUsage checks that the manager asks the guest agent for the memory
// and the CPU time when the helper cannot measure the microVM, and that it
// accepts only values that can be real.
func TestGuestUsage(t *testing.T) {
	te := newTestEnv(t)
	helper := helperproto.ControlResponse{OK: true}
	te.drv.mu.Lock()
	te.drv.control = func(_ string, _ helperproto.ControlRequest) helperproto.ControlResponse {
		te.drv.mu.Lock()
		defer te.drv.mu.Unlock()
		return helper
	}
	te.drv.mu.Unlock()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app")})
	g := te.drv.guest(sb.ID)
	g.features = append(g.features, guestproto.FeatureStats)
	te.mustOp(te.m.Start(t.Context(), sb.ID))
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })

	for _, tc := range []struct {
		name     string
		stats    guestproto.Stats
		mem, cpu int64
	}{
		{"real values", guestproto.Stats{MemoryBytes: 300 << 20, CPUNanos: 42}, 300 << 20, 42},
		{"negative values", guestproto.Stats{MemoryBytes: -1, CPUNanos: -1}, 0, 0},
		{"too large values", guestproto.Stats{MemoryBytes: maxMemoryUsage + 1, CPUNanos: maxCPUUsage + 1}, 0, 0},
	} {
		g.mu.Lock()
		g.stats = tc.stats
		g.mu.Unlock()
		if got := te.get(sb.ID); got.MemoryUsage != tc.mem || got.CPUUsage != tc.cpu {
			t.Errorf("%s: memory %d, CPU %d", tc.name, got.MemoryUsage, got.CPUUsage)
		}
	}

	// A helper that measures the sandbox wins.
	te.drv.mu.Lock()
	helper.MemoryBytes, helper.MemorySource = 7<<20, helperproto.MemorySourceRSS
	te.drv.mu.Unlock()
	n := len(g.ops(guestproto.OpStats))
	if got := te.get(sb.ID); got.MemoryUsage != 7<<20 || got.CPUUsage != 0 {
		t.Errorf("with a helper value: memory %d, CPU %d", got.MemoryUsage, got.CPUUsage)
	}
	if got := len(g.ops(guestproto.OpStats)); got != n {
		t.Errorf("%d calls to the guest, want none", got-n)
	}
}
