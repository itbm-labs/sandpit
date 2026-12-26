package sandbox

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// TestGetMemoryUsage checks that Get gives the memory that the helper
// reports for a running sandbox, and only a value that can be real.
func TestGetMemoryUsage(t *testing.T) {
	te := newTestEnv(t)
	// The disk check also asks the helper.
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
	answer.Store(&helperproto.ControlResponse{OK: true, MemoryBytes: 123 << 20, MemorySource: helperproto.MemorySourceCgroup})

	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	if got := te.get(sb.ID).MemoryUsage; got != 123<<20 {
		t.Fatalf("MemoryUsage = %d, want %d", got, 123<<20)
	}
	for _, tc := range []struct {
		name string
		resp helperproto.ControlResponse
		want int64
	}{
		{"pss", helperproto.ControlResponse{OK: true, MemoryBytes: 5 << 20, MemorySource: helperproto.MemorySourcePSS}, 5 << 20},
		{"rss", helperproto.ControlResponse{OK: true, MemoryBytes: 6 << 20, MemorySource: helperproto.MemorySourceRSS}, 6 << 20},
		{"no source", helperproto.ControlResponse{OK: true, MemoryBytes: 5 << 20}, 0},
		{"unknown source", helperproto.ControlResponse{OK: true, MemoryBytes: 5 << 20, MemorySource: "guess"}, 0},
		{"no memory", helperproto.ControlResponse{OK: true}, 0},
		{"negative", helperproto.ControlResponse{OK: true, MemoryBytes: -1, MemorySource: helperproto.MemorySourcePSS}, 0},
		{"too large", helperproto.ControlResponse{OK: true, MemoryBytes: maxMemoryUsage + 1, MemorySource: helperproto.MemorySourcePSS}, 0},
		{"not ok", helperproto.ControlResponse{MemoryBytes: 5 << 20, MemorySource: helperproto.MemorySourcePSS}, 0},
		{"error", helperproto.ControlResponse{Error: "no", MemoryBytes: 5 << 20, MemorySource: helperproto.MemorySourcePSS}, 0},
	} {
		answer.Store(&tc.resp)
		if got := te.get(sb.ID).MemoryUsage; got != tc.want {
			t.Errorf("%s: MemoryUsage = %d, want %d", tc.name, got, tc.want)
		}
	}

	// Lookup and List do not call the helper.
	n := calls.Load()
	if got, err := te.m.Lookup(sb.ID); err != nil || got.MemoryUsage != 0 {
		t.Fatalf("Lookup: MemoryUsage %d, %v", got.MemoryUsage, err)
	}
	for _, s := range te.m.List(context.Background(), ListFilter{}) {
		if s.MemoryUsage != 0 {
			t.Errorf("List: MemoryUsage %d", s.MemoryUsage)
		}
	}
	if calls.Load() != n {
		t.Errorf("Lookup and List made %d stats calls", calls.Load()-n)
	}

	// A stopped sandbox has no memory value, and Get does not call the
	// helper.
	te.mustOp(te.m.Stop(context.Background(), sb.ID, time.Second))
	n = calls.Load()
	if got := te.get(sb.ID); got.State != StateStopped || got.MemoryUsage != 0 {
		t.Fatalf("stopped: state %s, MemoryUsage %d", got.State, got.MemoryUsage)
	}
	if calls.Load() != n {
		t.Errorf("Get of a stopped sandbox made %d stats calls", calls.Load()-n)
	}
}

// TestGetMemoryUsageSlowHelper checks that a helper that does not answer
// delays Get by statusTimeout at most, and that Get still has the agent
// session. It also checks that only one stats call waits for the helper.
func TestGetMemoryUsageSlowHelper(t *testing.T) {
	te := newTestEnv(t)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var calls atomic.Int32
	te.drv.mu.Lock()
	te.drv.control = func(string, helperproto.ControlRequest) helperproto.ControlResponse {
		calls.Add(1)
		<-release
		return helperproto.ControlResponse{OK: true, MemoryBytes: 1 << 20, MemorySource: helperproto.MemorySourcePSS}
	}
	te.drv.mu.Unlock()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	start := time.Now()
	got := te.get(sb.ID)
	if d := time.Since(start); d > statusTimeout+time.Second {
		t.Errorf("Get took %v with a helper that does not answer", d)
	}
	if got.MemoryUsage != 0 || got.AgentSession == nil {
		t.Errorf("MemoryUsage %d, agent session %+v", got.MemoryUsage, got.AgentSession)
	}
	// A context that ends stops the wait too.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start = time.Now()
	if n := te.mi.memoryUsage(ctx, te.mi.mustEntry(t, sb.ID)); n != 0 {
		t.Errorf("memoryUsage = %d", n)
	}
	if d := time.Since(start); d > statusTimeout/2 {
		t.Errorf("memoryUsage took %v after the end of the context", d)
	}
	// The second wait used the call that was in progress.
	if n := calls.Load(); n != 1 {
		t.Errorf("the helper got %d stats calls, want 1", n)
	}
	// When the helper answers, the next Get gets the value.
	unblock()
	eventually(t, "the memory of the helper", func() bool { return te.get(sb.ID).MemoryUsage == 1<<20 })
}

// mustEntry returns the entry of a sandbox.
func (m *manager) mustEntry(t *testing.T, key string) *entry {
	t.Helper()
	e, xerr := m.lookup(key)
	if xerr != nil {
		t.Fatal(xerr)
	}
	return e
}

func TestMemoryKill(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	const limit, host = helperproto.MemoryKillLimit, helperproto.MemoryKillHost
	at := now.Add(-time.Minute).UnixMilli()
	for _, tc := range []struct {
		name   string
		n, at  int64
		reason string
		want   *MemoryKill
	}{
		{"limit", 3, at, limit, &MemoryKill{Reason: StopReasonMemoryLimit, Count: 3, At: now.Add(-time.Minute)}},
		{"host", 1, at, host, &MemoryKill{Reason: StopReasonHostMemory, Count: 1, At: now.Add(-time.Minute)}},
		{"time in the future", 1, now.Add(time.Hour).UnixMilli(), limit, &MemoryKill{Reason: StopReasonMemoryLimit, Count: 1, At: now}},
		{"an older helper", 0, 0, "", nil},
		{"no process", 0, at, limit, nil},
		{"negative", -1, at, limit, nil},
		{"too many", maxMemoryKills + 1, at, limit, nil},
		{"no time", 1, 0, limit, nil},
		{"unknown reason", 1, at, "\x1b[2J", nil},
	} {
		got := memoryKill(helperproto.ControlResponse{OK: true, MemoryKills: tc.n, MemoryKilledAt: tc.at, MemoryKillReason: tc.reason}, now)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestKillAlertsDue(t *testing.T) {
	start := time.Now()
	at := func(d time.Duration) time.Time { return start.Add(d) }
	kill := func(n int64, d time.Duration) *MemoryKill { return &MemoryKill{Count: n, At: at(d)} }
	var a killAlerts
	for _, tc := range []struct {
		name string
		k    *MemoryKill
		now  time.Duration
		want bool
	}{
		{"nothing", nil, time.Minute, false},
		{"older than the daemon", kill(2, -time.Hour), time.Minute, false},
		{"a new one", kill(3, 2*time.Minute), 3 * time.Minute, true},
		{"the same one", kill(3, 2*time.Minute), time.Hour, false},
		{"one more", kill(4, time.Hour), time.Hour, true},
		{"soon again", kill(9, time.Hour+time.Minute), time.Hour + 2*time.Minute, false},
		{"later", kill(9, time.Hour+time.Minute), 2 * time.Hour, true},
	} {
		if got := a.due(tc.k, start, at(tc.now)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The kernel kills a process of a program, and the sandbox continues to run:
// the user gets one alert, and Get tells it.
func TestMemoryKillAlert(t *testing.T) {
	te := newTestEnv(t, withUseInterval)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	var kills atomic.Int64
	te.drv.mu.Lock()
	te.drv.control = func(_ string, req helperproto.ControlRequest) helperproto.ControlResponse {
		resp := helperproto.ControlResponse{OK: req.Op == helperproto.OpStats}
		if n := kills.Load(); n > 0 {
			resp.MemoryKills, resp.MemoryKilledAt, resp.MemoryKillReason = n, time.Now().UnixMilli(), helperproto.MemoryKillLimit
		}
		return resp
	}
	te.drv.mu.Unlock()
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Resources: backend.Resources{MemoryBytes: 128 * mib}, Start: true})
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	if k := te.get(sb.ID).MemoryKill; k != nil {
		t.Errorf("a killed process with no report: %+v", k)
	}
	kills.Store(2)
	a := nextAlert(t, ch, events.AlertMemoryLimit)
	for _, want := range []string{"stopped 2 processes in sandbox shell-app", "its memory limit of 128 MiB", "continues to run", "sandpit update shell-app --memory SIZE"} {
		if !strings.Contains(a.Message, want) {
			t.Errorf("no %q in the alert %q", want, a.Message)
		}
	}
	if a.Details["processes"] != "2" || a.Details["reason"] != StopReasonMemoryLimit || a.Details["limit"] != "134217728" {
		t.Errorf("details %v", a.Details)
	}
	if got := te.get(sb.ID); got.State != StateRunning || got.StopReason != "" || got.MemoryKill == nil || got.MemoryKill.Count != 2 || got.MemoryKill.Reason != StopReasonMemoryLimit {
		t.Errorf("state %s, stop reason %q, %+v", got.State, got.StopReason, got.MemoryKill)
	}
	// The program starts again and again.
	kills.Store(5)
	time.Sleep(100 * time.Millisecond)
	noAlert(t, ch)
}
