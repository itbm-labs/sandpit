//go:build linux

package agent

import (
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// setClock sets the wall clock of the guest. A test replaces it.
var setClock = func(t time.Time) error {
	ts := unix.NsecToTimespec(t.UnixNano())
	return unix.ClockSettime(unix.CLOCK_REALTIME, &ts)
}

// opClock handles guestproto.OpClock: it sets the clock of the microVM to
// the time of the host when the difference is more than
// guestproto.MaxClockOffset.
func (a *agent) opClock(req guestproto.Request) guestproto.Response {
	if !a.opts.vm {
		return notSupported(guestproto.OpClock)
	}
	host := time.Unix(0, req.Clock)
	if !guestproto.ValidClock(host) {
		return errResp("the time of the host is not valid")
	}
	// Round(0) removes the monotonic reading, so that Sub uses the wall
	// clocks.
	offset := host.Sub(time.Now().Round(0))
	if offset.Abs() <= guestproto.MaxClockOffset {
		return guestproto.Response{OK: true}
	}
	if err := setClock(host); err != nil {
		a.log.printf("cannot set the clock: %v", err)
		return errResp("cannot set the clock: %v", err)
	}
	a.log.printf("the clock was wrong by %s; it now has the time of the host", offset.Round(time.Millisecond))
	return guestproto.Response{OK: true}
}
