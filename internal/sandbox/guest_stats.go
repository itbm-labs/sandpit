package sandbox

import (
	"context"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// guestStatsCall is one guestproto.OpStats call. done is closed when the
// call ends; stats is then set.
type guestStatsCall struct {
	done  chan struct{}
	stats guestproto.Stats
}

// guestUsage asks the guest agent of a microVM for the bytes of memory and
// the CPU time in nanoseconds that the guest uses (guestproto.OpStats). It
// is for a helper that cannot measure its guest. A value is 0 when the guest
// does not tell it, or when it cannot be real.
//
// As with helperStats, at most one call goes to the guest at a time, and a
// caller waits at most statusTimeout.
func (rt *runtime) guestUsage(ctx context.Context) (mem, cpu int64) {
	rt.hmu.Lock()
	c := rt.guestStats
	if c == nil {
		c = &guestStatsCall{done: make(chan struct{})}
		rt.guestStats = c
		go func() {
			c.stats = rt.readGuestStats()
			rt.hmu.Lock()
			rt.guestStats = nil
			rt.hmu.Unlock()
			close(c.done)
		}()
	}
	rt.hmu.Unlock()
	t := time.NewTimer(statusTimeout)
	defer t.Stop()
	select {
	case <-c.done:
	case <-t.C:
		return 0, 0
	case <-ctx.Done():
		return 0, 0
	}
	if n := c.stats.MemoryBytes; n > 0 && n <= maxMemoryUsage {
		mem = n
	}
	if n := c.stats.CPUNanos; n > 0 && n <= maxCPUUsage {
		cpu = n
	}
	return mem, cpu
}

// readGuestStats makes the call. It ends with the sessions of the sandbox.
func (rt *runtime) readGuestStats() guestproto.Stats {
	features, err := rt.guestFeatures(rt.ctx)
	if err != nil || !slices.Contains(features, guestproto.FeatureStats) {
		return guestproto.Stats{}
	}
	resp, err := rt.call(rt.ctx, guestproto.Request{Op: guestproto.OpStats})
	if err != nil || !resp.OK || resp.Stats == nil {
		return guestproto.Stats{}
	}
	return *resp.Stats
}
