package sandbox

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// TestMemoryAlerts checks when the memory use is news for the user.
func TestMemoryAlerts(t *testing.T) {
	var a memoryAlerts
	for i, tc := range []struct {
		n, limit int64
		want     bool
	}{
		{89, 100, false}, {90, 100, true}, {99, 100, false}, {81, 100, false}, {95, 100, false},
		{0, 100, false}, {95, 0, false}, {79, 100, false}, {120, 100, true},
	} {
		if got := a.due(tc.n, tc.limit); got != tc.want {
			t.Errorf("step %d: due(%d, %d) = %v", i, tc.n, tc.limit, got)
		}
	}
}

// TestWorkingSet checks that the manager uses only a value that can be real,
// and none from an older helper or from a microVM.
func TestWorkingSet(t *testing.T) {
	const cg = helperproto.MemorySourceCgroup
	for _, tc := range []struct {
		source    string
		work, mem int64
		want      int64
	}{
		{cg, 5, 10, 5}, {cg, 0, 10, 0}, {cg, -1, 10, 0}, {cg, 11, 10, 0},
		{cg, maxMemoryUsage + 1, maxMemoryUsage + 2, 0},
		{helperproto.MemorySourceRSS, 5, 10, 0}, {"", 5, 10, 0},
	} {
		if got := workingSet(helperproto.ControlResponse{MemorySource: tc.source, MemoryWorkingSet: tc.work, MemoryBytes: tc.mem}); got != tc.want {
			t.Errorf("workingSet(%+v) = %d", tc, got)
		}
	}
}

// TestMemoryUsageAlert checks the alert of a running sandbox: the file cache
// does not count, and the user gets one alert.
func TestMemoryUsageAlert(t *testing.T) {
	te := newTestEnv(t, withUseInterval)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	var work, calls atomic.Int64
	work.Store(50 * mib)
	te.drv.mu.Lock()
	te.drv.control = func(_ string, req helperproto.ControlRequest) helperproto.ControlResponse {
		calls.Add(1)
		return helperproto.ControlResponse{OK: req.Op == helperproto.OpStats, MemorySource: helperproto.MemorySourceCgroup,
			MemoryBytes: 127 * mib, MemoryWorkingSet: work.Load()}
	}
	te.drv.mu.Unlock()
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Resources: backend.Resources{MemoryBytes: 128 * mib}, Start: true})
	set := func(n int64) {
		work.Store(n)
		before := calls.Load()
		eventually(t, "three measurements", func() bool { return calls.Load()-before >= 3 })
	}
	set(100 * mib)
	noAlert(t, ch)
	work.Store(120 * mib)
	a := nextAlert(t, ch, events.AlertMemoryUsage)
	for _, want := range []string{"Sandbox shell-app uses 120 MiB of memory, 93 percent of its limit of 128 MiB.", "sandpit update shell-app --memory SIZE", "sandpit restart shell-app"} {
		if !strings.Contains(a.Message, want) {
			t.Errorf("no %q in the alert %q", want, a.Message)
		}
	}
	if a.Details["sandbox"] != "shell-app" || a.Details["percent"] != "93" || a.Details["limit"] != "134217728" {
		t.Errorf("details %v", a.Details)
	}
	set(126 * mib)
	noAlert(t, ch)
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Errorf("state %s", got.State)
	}
}
