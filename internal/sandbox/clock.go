package sandbox

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The clock of a microVM.
//
// The virtual clock of a microVM can stop while the host sleeps, for
// example when the user closes a laptop. The guest then has an old time,
// and TLS certificates, tokens and file times are wrong. Thus the daemon
// sends the time of the host to the guest agent (guestproto.OpClock): when
// the sandbox starts, every minute, and soon after the host wakes.

const (
	// defaultClockInterval is the time between two clock calls.
	defaultClockInterval = time.Minute
	// clockCheck is the time between two checks for a wake of the host.
	clockCheck = 5 * time.Second
	// clockTimeout is the time limit of one clock call. An answer that
	// needs more time can also have set an old time, so the loop then
	// makes the call again.
	clockTimeout = 2 * time.Second
)

// clockJumped tells if the wall clock of the host moved in a different way
// than its monotonic clock between two readings of time.Now. This is the
// case after a sleep, because the monotonic clock of Go stops while the
// host sleeps, and after a change of the time of the host.
func clockJumped(prev, now time.Time) bool {
	return clockJump(now.Round(0).Sub(prev.Round(0)), now.Sub(prev))
}

func clockJump(wall, mono time.Duration) bool {
	return (wall - mono).Abs() > guestproto.MaxClockOffset/2
}

// clockLoop gives the time of the host to the guest agent while the
// sessions run. It ends when the guest agent does not have
// guestproto.FeatureClock: a gVisor sandbox uses the clock of the host.
func (rt *runtime) clockLoop() {
	m := rt.m
	check := min(m.clockInterval, clockCheck)
	prev := time.Now()
	// next is the time of the next call. The zero time calls at once.
	var next time.Time
	for {
		now := time.Now()
		if clockJumped(prev, now) {
			m.log.Debug("the clock of the host jumped", "sandbox", rt.name)
			next = time.Time{}
		}
		prev = now
		if !now.Before(next) {
			switch err := rt.syncClock(); {
			case rt.ctx.Err() != nil:
				return
			case errors.Is(err, errNoClock):
				return
			case err != nil:
				// The next check tries again.
				m.log.Debug("cannot set the clock of the guest", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
			default:
				next = now.Add(m.clockInterval)
			}
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(check):
		}
	}
}

// errNoClock tells that the guest agent does not serve guestproto.OpClock.
var errNoClock = errors.New("the guest agent does not set the clock")

// syncClock sends the time of the host to the guest agent one time.
func (rt *runtime) syncClock() error {
	ctx, cancel := context.WithTimeout(rt.ctx, clockTimeout)
	defer cancel()
	features, err := rt.guestFeatures(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(features, guestproto.FeatureClock) {
		return errNoClock
	}
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpClock, Clock: time.Now().UnixNano()})
	if err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}
