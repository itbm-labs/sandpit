package sandbox

import (
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
)

// When the kernel kills a sandbox because of the memory, the sandbox tells
// the reason, and the user gets one alert. It stays after a restart of the
// daemon, until the next start.
func TestMemoryLimitStop(t *testing.T) {
	for _, tc := range []struct {
		reason string
		want   []string
	}{
		{StopReasonMemoryLimit, []string{"more than its memory limit of 256 MiB", "sandpit start d-box", "--memory"}},
		{StopReasonHostMemory, []string{"the host had no free memory", "sandpit start d-box"}},
	} {
		for _, daemonOff := range []bool{false, true} {
			name := tc.reason
			if daemonOff {
				name += " while the daemon is off"
			}
			t.Run(name, func(t *testing.T) {
				te := newTestEnv(t)
				sb := te.create(CreateRequest{Name: "d-box", Agent: "shell", Workspace: workspaceDir(t, "d"), Resources: backend.Resources{MemoryBytes: 256 << 20}})
				te.mustOp(te.m.Start(bg, sb.Name))
				ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
				defer cancel()
				if daemonOff {
					if err := te.m.Close(); err != nil {
						t.Fatal(err)
					}
					te.drv.crashFor(sb.ID, tc.reason)
					te.open(te.options())
				} else {
					te.drv.crashFor(sb.ID, tc.reason)
				}
				select {
				case ev := <-ch:
					a := ev.Data.(events.Alert)
					if a.Kind != events.AlertMemoryLimit || ev.Sandbox != sb.Name || a.Details["reason"] != tc.reason || a.Details["limit"] != "268435456" {
						t.Errorf("alert %+v", ev)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("no alert")
				}
				check := func(when string) {
					t.Helper()
					got := te.get(sb.ID)
					if got.State != StateStopped || got.StopReason != tc.reason {
						t.Fatalf("%s: state %s, reason %q", when, got.State, got.StopReason)
					}
					for _, w := range tc.want {
						if !strings.Contains(got.Error, w) {
							t.Errorf("%s: the error %q does not have %q", when, got.Error, w)
						}
					}
				}
				check("after the stop")
				te.reopen()
				check("after a restart of the daemon")
				select {
				case ev := <-ch:
					t.Errorf("a second alert %+v", ev)
				case <-time.After(50 * time.Millisecond):
				}

				te.mustOp(te.m.Start(bg, sb.Name))
				if got := te.get(sb.ID); got.State != StateRunning || got.StopReason != "" || got.Error != "" {
					t.Errorf("after a start: %s %q %q", got.State, got.StopReason, got.Error)
				}
				te.mustOp(te.m.Stop(bg, sb.Name, 0))
				if got := te.get(sb.ID); got.State != StateStopped || got.StopReason != "" || got.Error != "" {
					t.Errorf("after a user stop: %s %q %q", got.State, got.StopReason, got.Error)
				}
			})
		}
	}
}

// A sandbox that ends for another reason gets no reason and no alert.
func TestUnknownStop(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "d")})
	te.mustOp(te.m.Start(bg, sb.Name))
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.drv.crashFor(sb.ID, "a new reason")
	eventually(t, "the sandbox stops", func() bool { return te.get(sb.ID).State == StateStopped })
	if got := te.get(sb.ID); got.StopReason != "" || got.Error != "the sandbox stopped" {
		t.Errorf("reason %q, error %q", got.StopReason, got.Error)
	}
	select {
	case ev := <-ch:
		t.Errorf("alert %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestFormatLimit(t *testing.T) {
	for n, want := range map[int64]string{
		256 << 20: "256 MiB", 64 << 30: "64 GiB", 2 << 40: "2 TiB", 1536 << 20: "1536 MiB",
		1000: "1000 B", 100<<20 + 1: "100.0 MiB", 0: "0 B",
	} {
		if got := formatLimit(n); got != want {
			t.Errorf("formatLimit(%d) = %q, want %q", n, got, want)
		}
	}
}
