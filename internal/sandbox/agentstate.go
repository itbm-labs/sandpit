package sandbox

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The state of the agent of a sandbox.
//
// The guest agent follows the agent session (see internal/agentstate). Each
// runtime runs agentStateLoop. The loop keeps one guestproto.OpAgentState
// call open on the guest session, and reads one guestproto.AgentState frame
// for each change. The daemon keeps the last state in memory only: after a
// start of the daemon, the first frame gives it again.
//
// The frames are untrusted guest data. guestproto.ReadAgentState accepts
// only the known states and sources, and cleans the message. The loop
// reads at most one frame in agentStatePause, so a guest cannot fill the
// event bus. A frame that is not valid closes the stream, and the next call
// waits for a backoff.
//
// The loop stops quietly when the guest agent does not list
// guestproto.FeatureAgentState. The sandbox then has no AgentStatus.

const (
	// agentStatePause is the shortest time between two frames that the
	// daemon reads. The guest agent of Sandpit sends fewer.
	agentStatePause = 50 * time.Millisecond
	// agentStateBackoffMin and agentStateBackoffMax limit the wait before
	// a new call after a failed one.
	agentStateBackoffMin = 200 * time.Millisecond
	agentStateBackoffMax = 30 * time.Second
	// agentStateWarnFailures is the number of failed calls in a series
	// after which the loop logs a warning.
	agentStateWarnFailures = 5
	// agentStateSkew is the largest change of the start of a state that
	// the daemon ignores for the same occurrence of the state.
	agentStateSkew = 5 * time.Second
)

// errAgentStateOff tells that the guest agent does not follow the agent:
// it is too old.
var errAgentStateOff = errors.New("the guest agent does not tell the state of the agent")

// agentStateLoop keeps the state of the agent of a running sandbox.
func (rt *runtime) agentStateLoop() {
	m := rt.m
	if rt.agentHelper() {
		return
	}
	// The guest agent refuses the call while its boot steps run.
	select {
	case <-rt.ready:
	case <-rt.ctx.Done():
		return
	}
	backoff := agentStateBackoffMin
	failures := 0
	for {
		n, err := rt.followAgentState()
		if rt.ctx.Err() != nil {
			return
		}
		if errors.Is(err, errAgentStateOff) {
			m.log.Debug("the daemon does not know the state of the agent; a stop and a start of the sandbox update its guest agent", "sandbox", rt.name)
			return
		}
		if n > 0 {
			backoff, failures = agentStateBackoffMin, 0
		}
		failures++
		text := cleanText(err.Error(), maxErrText)
		// A guest agent that stops ends its calls before the sandbox ends.
		if failures == agentStateWarnFailures && !rt.stopping.Load() {
			m.log.Warn("the guest agent does not tell the state of the agent", "sandbox", rt.name, "err", text)
		} else {
			m.log.Debug("the agent state call ended", "sandbox", rt.name, "err", text)
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, agentStateBackoffMax)
	}
}

// agentHelper tells if the sandbox is a helper of Sandpit. A helper has no
// agent.
func (rt *runtime) agentHelper() bool {
	rt.m.mu.Lock()
	defer rt.m.mu.Unlock()
	return rt.e.sb.Helper != nil
}

// followAgentState makes one OpAgentState call and reads its frames until
// the stream ends. It returns the number of the frames. The error is never
// nil.
func (rt *runtime) followAgentState() (int, error) {
	features, err := rt.guestFeatures(rt.ctx)
	if err != nil {
		return 0, err
	}
	if !slices.Contains(features, guestproto.FeatureAgentState) {
		return 0, errAgentStateOff
	}
	st, _, err := rt.stream(rt.ctx, guestproto.Request{Op: guestproto.OpAgentState})
	if err != nil {
		if oldGuestText(err.Error()) {
			return 0, errAgentStateOff
		}
		return 0, err
	}
	defer st.Close()
	stop := context.AfterFunc(rt.ctx, func() { _ = st.Close() })
	defer stop()
	for n := 0; ; n++ {
		f, err := guestproto.ReadAgentState(st)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("the guest agent closed the call")
			}
			return n, err
		}
		if !rt.setAgentStatus(f) {
			return n, backend.ErrNotRunning
		}
		select {
		case <-rt.ctx.Done():
			return n, rt.ctx.Err()
		case <-time.After(agentStatePause):
		}
	}
}

// setAgentStatus records a frame of the guest agent and publishes a
// TypeAgentState event for a change. It returns false when the runtime is
// not the current runtime of the sandbox.
func (rt *runtime) setAgentStatus(f guestproto.AgentState) bool {
	m := rt.m
	now := time.Now()
	st := agentstate.Status{State: f.State, Source: f.Source, Guess: f.Guess, Message: f.Message, Since: now.Add(-f.Age()), Seq: f.Seq}
	m.mu.Lock()
	if rt.e.rt != rt || rt.e.gone || rt.ctx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	old := rt.agent
	if old != nil && old.Seq == st.Seq && old.State == st.State && old.Since.Sub(st.Since).Abs() < agentStateSkew {
		// The same occurrence: the time of the frames has a small error.
		st.Since = old.Since
	}
	if old != nil && *old == st {
		m.mu.Unlock()
		return true
	}
	rt.agent = &st
	ev := events.AgentStateEvent{
		Sandbox: rt.e.sb.Name, Agent: rt.e.sb.Agent, State: string(st.State), Since: st.Since.UTC(),
		Source: string(st.Source), Guess: st.Guess, Message: st.Message,
	}
	if old != nil {
		ev.Previous = string(old.State)
	}
	m.mu.Unlock()
	m.log.Debug("the state of the agent changed", "sandbox", ev.Sandbox, "state", ev.State, "source", ev.Source, "guess", ev.Guess)
	if m.bus != nil {
		m.bus.Publish(events.Event{Type: events.TypeAgentState, Sandbox: ev.Sandbox, Data: ev})
	}
	return true
}

// runningAgentStatus returns the state of the agent for Get and List, or
// nil when the sandbox does not run or the state is not known.
func (m *manager) runningAgentStatus(e *entry) *agentstate.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.rt == nil || e.rt.agent == nil || e.rt.ctx.Err() != nil || e.sb.State != StateRunning {
		return nil
	}
	st := *e.rt.agent
	return &st
}

// agentStatusOf implements Manager.AgentStatus.
func (m *manager) agentStatusOf(key string) (agentstate.Status, bool) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return agentstate.Status{}, false
	}
	st := m.runningAgentStatus(e)
	if st == nil {
		return agentstate.Status{}, false
	}
	return *st, true
}
