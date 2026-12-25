package sandbox

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// TestGetCPUUsage checks that Get gives the CPU time that the helper
// reports for a running sandbox, from the same stats call as the memory,
// and only a value that can be real.
func TestGetCPUUsage(t *testing.T) {
	te := newTestEnv(t)
	// The disk check also reads the counters.
	te.mi.diskInterval = time.Hour
	var calls atomic.Int32
	var answer atomic.Pointer[helperproto.ControlResponse]
	te.drv.mu.Lock()
	te.drv.control = func(_ string, req helperproto.ControlRequest) helperproto.ControlResponse {
		if req.Op != helperproto.OpStats {
			return helperproto.ControlResponse{OK: false, Error: "unknown control operation"}
		}
		calls.Add(1)
		return *answer.Load()
	}
	te.drv.mu.Unlock()
	answer.Store(&helperproto.ControlResponse{OK: true, MemoryBytes: 64 << 20, MemorySource: helperproto.MemorySourceCgroup,
		CPUNanos: 1_500_000_000, CPUSource: helperproto.CPUSourceCgroup})

	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	n := calls.Load()
	got := te.get(sb.ID)
	if got.CPUUsage != 1_500_000_000 || got.MemoryUsage != 64<<20 {
		t.Fatalf("CPUUsage %d, MemoryUsage %d", got.CPUUsage, got.MemoryUsage)
	}
	if c := calls.Load() - n; c != 1 {
		t.Errorf("Get made %d stats calls, want 1", c)
	}
	for _, tc := range []struct {
		name   string
		resp   helperproto.ControlResponse
		cpu    int64
		memory int64
	}{
		{"proc", helperproto.ControlResponse{OK: true, CPUNanos: 7, CPUSource: helperproto.CPUSourceProc}, 7, 0},
		{"rusage", helperproto.ControlResponse{OK: true, CPUNanos: 9, CPUSource: helperproto.CPUSourceRusage}, 9, 0},
		{"largest", helperproto.ControlResponse{OK: true, CPUNanos: maxCPUUsage, CPUSource: helperproto.CPUSourceProc}, maxCPUUsage, 0},
		{"memory only", helperproto.ControlResponse{OK: true, MemoryBytes: 5 << 20, MemorySource: helperproto.MemorySourcePSS}, 0, 5 << 20},
		{"cpu with a bad memory value", helperproto.ControlResponse{OK: true, MemoryBytes: -1, MemorySource: helperproto.MemorySourcePSS,
			CPUNanos: 11, CPUSource: helperproto.CPUSourceCgroup}, 11, 0},
		{"no source", helperproto.ControlResponse{OK: true, CPUNanos: 5}, 0, 0},
		{"unknown source", helperproto.ControlResponse{OK: true, CPUNanos: 5, CPUSource: "guess"}, 0, 0},
		{"zero", helperproto.ControlResponse{OK: true, CPUSource: helperproto.CPUSourceCgroup}, 0, 0},
		{"negative", helperproto.ControlResponse{OK: true, CPUNanos: -1, CPUSource: helperproto.CPUSourceCgroup}, 0, 0},
		{"too large", helperproto.ControlResponse{OK: true, CPUNanos: maxCPUUsage + 1, CPUSource: helperproto.CPUSourceCgroup}, 0, 0},
		{"not ok", helperproto.ControlResponse{CPUNanos: 5, CPUSource: helperproto.CPUSourceCgroup}, 0, 0},
	} {
		answer.Store(&tc.resp)
		if got := te.get(sb.ID); got.CPUUsage != tc.cpu || got.MemoryUsage != tc.memory {
			t.Errorf("%s: CPUUsage %d, MemoryUsage %d; want %d, %d", tc.name, got.CPUUsage, got.MemoryUsage, tc.cpu, tc.memory)
		}
	}

	// Lookup does not call the helper.
	n = calls.Load()
	if got, err := te.m.Lookup(sb.ID); err != nil || got.CPUUsage != 0 {
		t.Fatalf("Lookup: CPUUsage %d, %v", got.CPUUsage, err)
	}
	if calls.Load() != n {
		t.Errorf("Lookup made %d stats calls", calls.Load()-n)
	}

	// A stopped sandbox has no CPU value.
	te.mustOp(te.m.Stop(context.Background(), sb.ID, time.Second))
	if got := te.get(sb.ID); got.State != StateStopped || got.CPUUsage != 0 {
		t.Fatalf("stopped: state %s, CPUUsage %d", got.State, got.CPUUsage)
	}
}

// TestListUsage checks List with Usage: it fills the memory and the CPU
// time of each running sandbox, and nothing for a stopped sandbox. It
// asks at most maxUsageCalls helpers at the same time. List without Usage
// does not call the helpers.
func TestListUsage(t *testing.T) {
	te := newTestEnv(t)
	// The disk check also reads the counters.
	te.mi.diskInterval = time.Hour
	const running = maxUsageCalls + 3
	var mu sync.Mutex
	var active, most, calls int
	ids := map[string]int64{}
	te.drv.mu.Lock()
	te.drv.control = func(id string, req helperproto.ControlRequest) helperproto.ControlResponse {
		if req.Op != helperproto.OpStats {
			return helperproto.ControlResponse{OK: false, Error: "unknown control operation"}
		}
		mu.Lock()
		active++
		calls++
		most = max(most, active)
		v := ids[id]
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return helperproto.ControlResponse{OK: true, MemoryBytes: v << 20, MemorySource: helperproto.MemorySourcePSS,
			CPUNanos: v * 1000, CPUSource: helperproto.CPUSourceProc}
	}
	te.drv.mu.Unlock()
	want := map[string]int64{}
	for i := range running {
		sb := te.create(CreateRequest{Agent: "claude", Name: fmt.Sprintf("run%02d", i), Workspace: workspaceDir(t, "app"), Start: true})
		mu.Lock()
		ids[sb.ID] = int64(i + 1)
		mu.Unlock()
		want[sb.Name] = int64(i + 1)
		eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	}
	stopped := te.create(CreateRequest{Agent: "claude", Name: "stopped", Workspace: workspaceDir(t, "app")})

	mu.Lock()
	calls, most = 0, 0
	mu.Unlock()
	for _, sb := range te.m.List(context.Background(), ListFilter{}) {
		if sb.CPUUsage != 0 || sb.MemoryUsage != 0 {
			t.Errorf("List without usage: %s has CPUUsage %d, MemoryUsage %d", sb.Name, sb.CPUUsage, sb.MemoryUsage)
		}
	}
	mu.Lock()
	if calls != 0 {
		t.Errorf("List without usage made %d stats calls", calls)
	}
	mu.Unlock()

	list := te.m.List(context.Background(), ListFilter{Usage: true})
	if len(list) != running+1 {
		t.Fatalf("List gave %d sandboxes, want %d", len(list), running+1)
	}
	for i, sb := range list {
		if i > 0 && list[i-1].Name >= sb.Name {
			t.Errorf("List is not sorted by name: %s before %s", list[i-1].Name, sb.Name)
		}
		if sb.Name == stopped.Name {
			if sb.CPUUsage != 0 || sb.MemoryUsage != 0 {
				t.Errorf("stopped sandbox: CPUUsage %d, MemoryUsage %d", sb.CPUUsage, sb.MemoryUsage)
			}
			continue
		}
		v := want[sb.Name]
		if sb.CPUUsage != v*1000 || sb.MemoryUsage != v<<20 {
			t.Errorf("%s: CPUUsage %d, MemoryUsage %d; want %d, %d", sb.Name, sb.CPUUsage, sb.MemoryUsage, v*1000, v<<20)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != running {
		t.Errorf("List with usage made %d stats calls, want %d", calls, running)
	}
	if most > maxUsageCalls || most < 2 {
		t.Errorf("List with usage made %d stats calls at the same time, want 2 to %d", most, maxUsageCalls)
	}
}

// TestListUsageSlowHelper checks that a helper that does not answer
// delays List with Usage by statusTimeout at most, and that the other
// sandboxes still get their values.
func TestListUsageSlowHelper(t *testing.T) {
	te := newTestEnv(t)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var slowID atomic.Value
	slowID.Store("")
	te.drv.mu.Lock()
	te.drv.control = func(id string, req helperproto.ControlRequest) helperproto.ControlResponse {
		if id == slowID.Load().(string) {
			<-release
		}
		return helperproto.ControlResponse{OK: true, CPUNanos: 42, CPUSource: helperproto.CPUSourceRusage}
	}
	te.drv.mu.Unlock()
	slow := te.create(CreateRequest{Agent: "claude", Name: "slow", Workspace: workspaceDir(t, "app"), Start: true})
	fast := te.create(CreateRequest{Agent: "claude", Name: "fast", Workspace: workspaceDir(t, "app"), Start: true})
	for _, id := range []string{slow.ID, fast.ID} {
		eventually(t, "helper session", func() bool { return te.gw.served(id) > 0 })
	}
	slowID.Store(slow.ID)
	start := time.Now()
	list := te.m.List(context.Background(), ListFilter{Usage: true})
	if d := time.Since(start); d > statusTimeout+time.Second {
		t.Errorf("List took %v with a helper that does not answer", d)
	}
	for _, sb := range list {
		want := int64(42)
		if sb.ID == slow.ID {
			want = 0
		}
		if sb.CPUUsage != want {
			t.Errorf("%s: CPUUsage %d, want %d", sb.Name, sb.CPUUsage, want)
		}
	}
}
