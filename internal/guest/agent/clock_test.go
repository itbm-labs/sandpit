//go:build linux

package agent

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestOpClock(t *testing.T) {
	old := setClock
	t.Cleanup(func() { setClock = old })
	var set []time.Time
	var fail error
	setClock = func(at time.Time) error {
		set = append(set, at)
		return fail
	}
	log := &testWriter{}
	a := &agent{log: newLogger(log), opts: options{vm: true}}
	call := func(at time.Time) guestproto.Response {
		set = nil
		return a.opClock(guestproto.Request{Op: guestproto.OpClock, Clock: at.UnixNano()})
	}

	if resp := call(time.Now()); !resp.OK || len(set) != 0 {
		t.Errorf("a correct clock: %+v, set %v", resp, set)
	}
	for _, offset := range []time.Duration{-time.Hour, 3 * time.Second} {
		at := time.Now().Add(offset)
		if resp := call(at); !resp.OK || len(set) != 1 || !set[0].Equal(at.Round(0)) {
			t.Errorf("a clock with an offset of %v: %+v, set %v", offset, resp, set)
		}
	}
	if !strings.Contains(log.String(), "the clock was wrong by -1h0m0s") {
		t.Errorf("the log:\n%s", log.String())
	}
	if resp := call(time.Unix(0, 0)); resp.OK || len(set) != 0 {
		t.Errorf("a time that is not valid: %+v, set %v", resp, set)
	}
	fail = errors.New("operation not permitted")
	if resp := call(time.Now().Add(time.Hour)); resp.OK || !strings.Contains(resp.Error, "operation not permitted") {
		t.Errorf("an error: %+v", resp)
	}
}

// TestClockFeature checks that only the guest agent of a microVM sets the
// clock.
func TestClockFeature(t *testing.T) {
	a := &agent{log: newLogger(&testWriter{})}
	if resp := a.opClock(guestproto.Request{Op: guestproto.OpClock, Clock: time.Now().UnixNano()}); resp.OK {
		t.Error("a gVisor sandbox sets the clock")
	}
	if slices.Contains(a.featureList(), guestproto.FeatureClock) {
		t.Error("a gVisor sandbox lists the clock feature")
	}
	a.opts.vm = true
	if f := a.featureList(); !slices.Contains(f, guestproto.FeatureClock) || !slices.IsSorted(f) {
		t.Errorf("the features of a microVM: %q", f)
	}
	a.opts.build = &buildTarget{}
	if slices.Contains(a.featureList(), guestproto.FeatureClock) {
		t.Error("a builder VM lists the clock feature")
	}
}
