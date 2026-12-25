package sandbox

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/events"
)

// TestHostDiskAlert checks the alert for a host with little free space: one
// alert while a sandbox runs, with the largest sandboxes, and the next one
// only after the free space was good.
func TestHostDiskAlert(t *testing.T) {
	const gib = 1 << 30
	var free, checks atomic.Int64
	free.Store(100 * gib)
	te := newTestEnv(t, func(te *testEnv, _ *Options) {
		te.diskFree = func(string) (int64, error) {
			checks.Add(1)
			if n := free.Load(); n >= 0 {
				return n, nil
			}
			return 0, errors.New("statfs failed")
		}
	})
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	for i, n := range []int64{1, 40, 7, 20} {
		name := string(rune('a'+i)) + "-box"
		sb := te.create(CreateRequest{Name: name, Agent: "shell", Workspace: workspaceDir(t, name)})
		te.drv.setUsage(sb.ID, n*mib)
	}
	// The next question for the size of a sandbox measures it again.
	te.mi.mu.Lock()
	for _, e := range te.mi.byID {
		e.usageAt = time.Time{}
	}
	te.mi.mu.Unlock()
	set := func(n int64) {
		free.Store(n)
		before := checks.Load()
		eventually(t, "two checks of the free space", func() bool { return checks.Load()-before >= 2 })
	}

	// With no sandbox that runs, the manager does not check.
	free.Store(5 * gib)
	noAlert(t, ch)
	// Before a start, it does.
	te.mustOp(te.m.Start(bg, "a-box"))
	a := nextAlert(t, ch, events.AlertHostDisk)
	for _, want := range []string{"only 5 GiB free", "The largest sandboxes are b-box (40 MiB), d-box (20 MiB) and c-box (7 MiB).", "sandpit df", "sandpit template prune --all", "sandpit rm NAME"} {
		if !strings.Contains(a.Message, want) {
			t.Errorf("no %q in the alert %q", want, a.Message)
		}
	}
	if a.Details["free"] != "5368709120" || a.Details["limit"] != "10737418240" || a.Details["sandboxes"] != "b-box,d-box,c-box" {
		t.Errorf("details %v", a.Details)
	}
	// Less space, an error, and a value near the level send no new alert.
	for _, n := range []int64{2 * gib, -1, diskspace.LowBytes, 9 * gib} {
		set(n)
	}
	noAlert(t, ch)
	set(100 * gib)
	set(diskspace.LowBytes - 1)
	nextAlert(t, ch, events.AlertHostDisk)
	noAlert(t, ch)
}

// TestHostDiskCreate checks the alert before a create, with no sandbox on
// the host.
func TestHostDiskCreate(t *testing.T) {
	te := newTestEnv(t, func(te *testEnv, _ *Options) {
		te.diskFree = func(string) (int64, error) { return 1 << 30, nil }
	})
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.create(CreateRequest{Name: "box", Agent: "shell", Workspace: workspaceDir(t, "box")})
	if a := nextAlert(t, ch, events.AlertHostDisk); !strings.Contains(a.Message, "only 1 GiB free") {
		t.Errorf("alert %+v", a)
	}
	noAlert(t, ch)
}
