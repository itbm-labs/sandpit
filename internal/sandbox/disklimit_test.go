package sandbox

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
)

const mib = 1 << 20

// nextAlert waits for the next alert of ch and checks its kind.
func nextAlert(t *testing.T, ch <-chan events.Event, kind string) events.Alert {
	t.Helper()
	select {
	case ev := <-ch:
		a := ev.Data.(events.Alert)
		if a.Kind != kind {
			t.Fatalf("alert %+v, want the kind %s", a, kind)
		}
		return a
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s alert", kind)
	}
	return events.Alert{}
}

func noAlert(t *testing.T, ch <-chan events.Event) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("an alert that is not needed: %+v", ev)
	default:
	}
}

// setUsageAndWait sets the disk use of a running sandbox and waits until
// the disk loop used the value.
func (te *testEnv) setUsageAndWait(id string, n int64) {
	te.t.Helper()
	te.drv.setUsage(id, n)
	before := te.drv.diskCalls.Load()
	eventually(te.t, "two disk checks", func() bool { return te.drv.diskCalls.Load()-before >= 2 })
}

func TestDiskLimit(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Name: "d-box", Agent: "shell", Workspace: workspaceDir(t, "d"), Resources: backend.Resources{DiskBytes: 100 * mib}})
	te.drv.setUsage(sb.ID, 10*mib)
	te.mustOp(te.m.Start(bg, sb.Name))
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()

	// One alert at 80 percent and one at 90 percent.
	te.setUsageAndWait(sb.ID, 79*mib)
	noAlert(t, ch)
	te.setUsageAndWait(sb.ID, 82*mib)
	a := nextAlert(t, ch, events.AlertDiskUsage)
	if a.Details["percent"] != "82" || a.Details["bytes"] != strconv.Itoa(82*mib) || a.Details["limit"] != strconv.Itoa(100*mib) ||
		!strings.Contains(a.Message, "82 MiB, 82 percent of its limit of 100 MiB") {
		t.Errorf("alert %+v", a)
	}
	// Up and down near a level sends no new alert.
	te.setUsageAndWait(sb.ID, 78*mib)
	te.setUsageAndWait(sb.ID, 85*mib)
	noAlert(t, ch)
	// While it runs, a disk that is full to its limit is not above it.
	te.setUsageAndWait(sb.ID, 100*mib)
	nextAlert(t, ch, events.AlertDiskUsage)
	noAlert(t, ch)
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("the state at the limit is %s, want running", got.State)
	}
	usage, list := te.m.DiskUsage(bg)
	if usage <= 0 || len(list) != 1 || list[0].Bytes != 100*mib || list[0].Name != sb.Name {
		t.Fatalf("disk usage %d %+v", usage, list)
	}
	// After a clean-up, the levels send an alert again.
	te.setUsageAndWait(sb.ID, 10*mib)
	te.setUsageAndWait(sb.ID, 95*mib)
	if a := nextAlert(t, ch, events.AlertDiskUsage); a.Details["percent"] != "95" {
		t.Errorf("alert %+v", a)
	}
	noAlert(t, ch)

	// Above the limit, the disk check sends one alert and stops the
	// sandbox, so that the guest cannot fill the host file system.
	states, cancelStates := te.bus.Subscribe(events.Filter{Types: []string{events.TypeSandboxState}})
	defer cancelStates()
	te.drv.setUsage(sb.ID, 100*mib+1)
	if a := nextAlert(t, ch, events.AlertDiskLimit); a.Details["bytes"] != strconv.Itoa(100*mib+1) || !strings.Contains(a.Message, "sandpit start d-box") {
		t.Errorf("alert %+v", a)
	}
	eventually(t, "the sandbox stops at its disk limit", func() bool {
		got := te.get(sb.ID)
		return got.State == StateStopped && got.StopReason == StopReasonDiskLimit
	})
	got := te.get(sb.ID)
	for _, w := range []string{"more than its limit of 100 MiB", "sandpit start d-box", "64 MiB more", "--disk"} {
		if !strings.Contains(got.Error, w) {
			t.Errorf("the error %q does not have %q", got.Error, w)
		}
	}
	// The cause is there from the start of the stop: a client asks for it
	// when its session ends.
	for _, w := range []State{StateStopping, StateStopped} {
		if ev := (<-states).Data.(stateEvent); ev.State != string(w) || ev.Error != got.Error {
			t.Errorf("state event %+v, want %s with the error of the sandbox", ev, w)
		}
	}
	time.Sleep(100 * time.Millisecond)
	noAlert(t, ch)
}

// A sandbox above its disk limit starts with a margin, so that the user can
// rescue the work. It stops above the margin. When the disk use goes below
// the limit, the limit applies again.
func TestDiskLimitMargin(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Name: "d-box", Agent: "shell", Workspace: workspaceDir(t, "d"), Resources: backend.Resources{DiskBytes: 100 * mib}})
	te.drv.setUsage(sb.ID, 300*mib)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.mustOp(te.m.Start(bg, sb.Name))
	if a := nextAlert(t, ch, events.AlertDiskUsage); a.Details["percent"] != "300" ||
		!strings.Contains(a.Message, "uses 300 MiB, more than its limit of 100 MiB. The daemon stops it above 364 MiB") {
		t.Errorf("alert %+v", a)
	}
	if got := te.get(sb.ID); got.State != StateRunning || got.DiskStop != 364*mib {
		t.Fatalf("after the start: state %s, disk stop %d", got.State, got.DiskStop)
	}
	te.setUsageAndWait(sb.ID, 364*mib)
	noAlert(t, ch)

	// The margin stays after a restart of the daemon.
	te.reopen()
	te.setUsageAndWait(sb.ID, 363*mib)
	if got := te.get(sb.ID); got.State != StateRunning || got.DiskStop != 364*mib {
		t.Fatalf("after a restart of the daemon: state %s, disk stop %d", got.State, got.DiskStop)
	}
	te.drv.setUsage(sb.ID, 364*mib+1)
	nextAlert(t, ch, events.AlertDiskLimit)
	eventually(t, "the sandbox stops above its margin", func() bool { return te.get(sb.ID).State == StateStopped })
	if got := te.get(sb.ID); got.StopReason != StopReasonDiskLimit || !strings.Contains(got.Error, "limit of 100 MiB and the margin of 64 MiB of this start") {
		t.Errorf("reason %q, error %q", got.StopReason, got.Error)
	}

	// The next start has a new margin. After a clean-up, the run has the
	// limit again.
	te.mustOp(te.m.Start(bg, sb.Name))
	nextAlert(t, ch, events.AlertDiskUsage)
	te.setUsageAndWait(sb.ID, 50*mib)
	eventually(t, "the margin ends", func() bool { return te.get(sb.ID).DiskStop == 0 })
	noAlert(t, ch)
	te.drv.setUsage(sb.ID, 100*mib+1)
	nextAlert(t, ch, events.AlertDiskLimit)
	eventually(t, "the sandbox stops at its limit", func() bool { return te.get(sb.ID).State == StateStopped })
	if got := te.get(sb.ID); strings.Contains(got.Error, "margin") {
		t.Errorf("error %q", got.Error)
	}
	// A start below the limit has no margin.
	te.drv.setUsage(sb.ID, 20*mib)
	te.mustOp(te.m.Start(bg, sb.Name))
	if got := te.get(sb.ID); got.State != StateRunning || got.DiskStop != 0 || got.Error != "" || got.StopReason != "" {
		t.Errorf("after a clean start: %s %d %q %q", got.State, got.DiskStop, got.Error, got.StopReason)
	}
}

func TestDiskMargin(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct{ limit, n, want int64 }{
		{64 * gib, 10 * gib, 64 * gib},
		{64 * gib, 64 * gib, 64 * gib},
		{64 * gib, 64*gib + 1, 65*gib + 1},
		{10 * gib, 11 * gib, 11*gib + 512*mib},
		{64 * mib, 200 * mib, 264 * mib},
	} {
		if got := diskStopFor(tc.limit, tc.n); got != tc.want {
			t.Errorf("diskStopFor(%d, %d) = %d, want %d", tc.limit, tc.n, got, tc.want)
		}
	}
}

func TestDiskLevel(t *testing.T) {
	for _, tc := range []struct {
		old  int
		n    int64
		want int
	}{
		{0, 0, 0}, {0, 79, 0}, {0, 80, 80}, {0, 89, 80}, {0, 90, 90}, {0, 200, 90},
		{80, 76, 80}, {80, 74, 0}, {80, 90, 90},
		{90, 86, 90}, {90, 84, 80}, {90, 76, 80}, {90, 74, 0},
	} {
		if got := diskLevel(tc.old, 100, tc.n); got != tc.want {
			t.Errorf("diskLevel(%d, 100, %d) = %d, want %d", tc.old, tc.n, got, tc.want)
		}
	}
}
