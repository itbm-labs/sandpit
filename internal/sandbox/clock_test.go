package sandbox

import (
	"context"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestClockJump(t *testing.T) {
	for _, tt := range []struct {
		name       string
		wall, mono time.Duration
		want       bool
	}{
		{"the clocks agree", 5 * time.Second, 5 * time.Second, false},
		{"a small correction of the wall clock", 5*time.Second + 100*time.Millisecond, 5 * time.Second, false},
		{"the host slept", time.Hour, 5 * time.Second, true},
		{"the user set the clock back", -time.Hour, 5 * time.Second, true},
	} {
		if got := clockJump(tt.wall, tt.mono); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
	now := time.Now()
	if clockJumped(now, now.Add(time.Minute)) {
		t.Error("a minute with no sleep is a jump")
	}
}

// TestClockLoop checks that the daemon sends its time to a guest agent with
// the clock feature, again and again, also after an error of the guest.
func TestClockLoop(t *testing.T) {
	te := newTestEnv(t)
	te.mi.clockInterval = 20 * time.Millisecond
	sb := te.create(CreateRequest{Agent: "claude", Name: "clock", Workspace: workspaceDir(t, "clock")})
	g := te.drv.guest(sb.ID)
	g.features = append(g.features, guestproto.FeatureClock)
	g.clockFail = "cannot set the clock: operation not permitted\x1b[2J"
	before := time.Now()
	te.mustOp(te.m.Start(context.Background(), sb.ID))
	eventually(t, "a call after an error", func() bool { return len(g.ops(guestproto.OpClock)) >= 2 })
	g.mu.Lock()
	g.clockFail = ""
	g.mu.Unlock()
	n := len(g.ops(guestproto.OpClock))
	eventually(t, "more calls", func() bool { return len(g.ops(guestproto.OpClock)) >= n+3 })
	for _, r := range g.ops(guestproto.OpClock) {
		if at := time.Unix(0, r.Clock); at.Before(before.Round(0)) || at.After(time.Now()) {
			t.Errorf("the time of the host: %v", at)
		}
	}
}

// TestClockLoopNoFeature checks that the daemon makes no clock call to a
// guest agent with no clock feature.
func TestClockLoopNoFeature(t *testing.T) {
	te := newTestEnv(t)
	te.mi.clockInterval = 20 * time.Millisecond
	sb := te.create(CreateRequest{Agent: "claude", Name: "noclock", Workspace: workspaceDir(t, "noclock"), Start: true})
	g := te.drv.guest(sb.ID)
	time.Sleep(200 * time.Millisecond)
	if n := len(g.ops(guestproto.OpClock)); n != 0 {
		t.Errorf("%d clock calls", n)
	}
}
