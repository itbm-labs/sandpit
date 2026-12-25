package sandbox

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The checks at a stop.
//
// In clone mode and in review mode, the work of the agent is only on the
// sandbox disk until the user takes it. Before each stop, the manager counts
// this work, so that a removal of the stopped sandbox can ask first. In clone
// mode, it also gets the commits (clonesync.go).
//
// A process of the sandbox can write a file or make a commit at any time, also
// when it gets the SIGTERM of the stop. So the manager first ends the
// processes (guestproto.OpQuiesce), then it counts, and then it stops the guest.
// When it cannot end the processes, for example with an older guest agent, or
// when the count does not work, the state stays Unchecked. The removal then
// asks, also with no known work.

// quiesceSlack is the time that a guest agent gets for its answer after the
// stop timeout: the wait after SIGKILL, and the call.
const quiesceSlack = 5 * time.Second

// checkAtStop ends the processes of a running sandbox in clone mode or in
// review mode, and counts the work that is only on its disk. timeout is the
// timeout of the stop, and cloneTimeout limits the check of the clone. progress
// can be nil. The caller holds the operation lock of e, and stops the sandbox
// next: the sandbox starts no process any more.
func (m *manager) checkAtStop(ctx context.Context, e *entry, timeout, cloneTimeout time.Duration, progress func(string)) {
	m.checkAtStopFor(ctx, e, timeout, cloneTimeout, "", "", progress)
}

// checkAtStopFor is checkAtStop before a doStopFor with the same reason and
// msg.
func (m *manager) checkAtStopFor(ctx context.Context, e *entry, timeout, cloneTimeout time.Duration, reason, msg string, progress func(string)) {
	sb, _ := m.snapshot(e)
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	clone := sb.Clone != nil && sb.Clone.Ready
	if rt == nil || sb.State != StateRunning || !clone && sb.Mode != ModeReview {
		return
	}
	// The sessions end now, because of the stop (doStop). A client that then
	// asks for a check of the clone waits for this one (checkCloneNow). A
	// daemon that ends during the checks does not start the sandbox again.
	m.update(e, func(s *Sandbox) { s.State, s.Error, s.StopReason, s.KeepRunning = StateStopping, msg, reason, false })
	rt.stopping.Store(true)
	last := rt.quiesce(ctx, timeout)
	if clone {
		m.cloneAtStop(ctx, e, rt, cloneTimeout, last, progress)
	} else {
		m.reviewAtStop(ctx, e, last)
	}
}

// quiesce ends all processes of the guest for a stop, with SIGTERM and after
// timeout with SIGKILL. It tells if no process runs any more.
func (rt *runtime) quiesce(ctx context.Context, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, timeout+quiesceSlack)
	defer cancel()
	features, err := rt.guestFeatures(ctx)
	if errors.Is(err, errGuestChanged) {
		features, err = rt.guestFeatures(ctx)
	}
	if err == nil && !slices.Contains(features, guestproto.FeatureQuiesce) {
		rt.m.log.Debug("an older guest agent cannot end the processes before the last check of a sandbox", "sandbox", rt.name)
		return false
	}
	var resp guestproto.Response
	if err == nil {
		resp, err = rt.call(ctx, guestproto.Request{Op: guestproto.OpQuiesce, TimeoutMS: guestproto.ShutdownTimeoutMS(timeout)})
	}
	switch {
	case err != nil:
		rt.m.log.Info("cannot end the processes of a sandbox before its last check", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
	case resp.Running:
		rt.m.log.Info("a process of a sandbox did not end before the last check", "sandbox", rt.name)
	}
	return err == nil && !resp.Running
}
