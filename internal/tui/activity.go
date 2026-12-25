package tui

import (
	"cmp"
	"slices"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// activityTime is the width of the time in the ACTIVITY column, for
// example " (59m)". It does not change with the time, so the columns do not
// move.
const activityTime = 6

// agentState returns what the agent of a sandbox does now, or "" when it is
// not known.
func agentState(sb *api.Sandbox) agentstate.State {
	if sb.AgentStatus == nil || sb.State != api.SandboxStateRunning {
		return ""
	}
	return agentstate.State(sb.AgentStatus.State)
}

// activity is the text of the ACTIVITY column, for example "waits for
// input (3m)", or "".
func activity(sb *api.Sandbox, now time.Time) string {
	s := agentState(sb)
	if s == "" {
		return ""
	}
	return agentstate.Activity(s, sb.AgentStatus.Guess, sb.AgentStatus.Since, now)
}

// activityWidth returns the width of the ACTIVITY column, or 0 when no
// agent has a known state. An older daemon gives no state.
func activityWidth(rows []row) int {
	w := 0
	for _, r := range rows {
		if text := activity(&r.sb, time.Time{}); text != "" {
			w = max(w, width(text)+activityTime)
		}
	}
	if w == 0 {
		return 0
	}
	return max(w, len("ACTIVITY"))
}

// activity returns the style of the state of an agent.
func (s *styles) activity(st agentstate.State) lipgloss.Style {
	switch {
	case st.Waiting():
		return s.warn
	case st == agentstate.Failed:
		return s.bad
	case st == agentstate.Finished:
		return s.good
	case st == agentstate.Working:
		return lipgloss.NewStyle()
	}
	return s.faint
}

// sortSandboxes sorts a list by name, with the agents that wait for the
// user first. An agent that needs a permission is before one that needs an
// answer, and the longest wait is first. The other states do not change
// the order, because the rows would move all the time.
func sortSandboxes(list []api.Sandbox) {
	slices.SortStableFunc(list, func(a, b api.Sandbox) int { return compareSandboxes(&a, &b) })
}

func compareSandboxes(a, b *api.Sandbox) int {
	sa, sb := agentState(a), agentState(b)
	if sa.Waiting() != sb.Waiting() {
		if sa.Waiting() {
			return -1
		}
		return 1
	}
	if sa.Waiting() {
		if c := cmp.Or(cmp.Compare(sa.Rank(), sb.Rank()), a.AgentStatus.Since.Compare(b.AgentStatus.Since)); c != 0 {
			return c
		}
	}
	return cmp.Compare(a.Name, b.Name)
}

// waiting returns the number of agents that wait for the user.
func (e *env) waiting() int {
	n := 0
	for i := range e.rows {
		if agentState(&e.rows[i].sb).Waiting() {
			n++
		}
	}
	return n
}

// setAgentStatus changes the row of a sandbox for an agent.state event. It
// tells if the rows have the sandbox.
func (e *env) setAgentStatus(ev api.Event) bool {
	name, _ := ev.Data["sandbox"].(string)
	state, _ := ev.Data["state"].(string)
	i := e.find("", name)
	if i < 0 {
		return false
	}
	since, _ := ev.Data["since"].(string)
	at, err := time.Parse(time.RFC3339Nano, since)
	if err != nil {
		at = ev.Time
	}
	old := e.rows[i].sb.AgentStatus
	if old != nil && at.Before(old.Since) {
		return true // a list was faster than the event
	}
	source, _ := ev.Data["source"].(string)
	guess, _ := ev.Data["guess"].(bool)
	st := &api.AgentStatus{State: api.AgentState(state), Source: api.AgentStatusSource(source), Guess: guess, Since: at}
	if msg, _ := ev.Data["message"].(string); msg != "" {
		st.Message = &msg
	}
	e.rows[i].sb.AgentStatus = st
	return true
}

// sortRows sorts the rows as sortSandboxes does.
func (e *env) sortRows() {
	slices.SortStableFunc(e.rows, func(a, b row) int { return compareSandboxes(&a.sb, &b.sb) })
}

// activityFields returns the state and the message of the agent for the
// detail view.
func (e *env) activityFields(sb *api.Sandbox) (state, message string) {
	state = activity(sb, e.o.Now())
	if state == "" {
		return "", ""
	}
	if sb.AgentStatus.Guess {
		state += ", a guess from the terminal output"
	}
	if sb.AgentStatus.Message != nil {
		message = termtext.OneLine(*sb.AgentStatus.Message, maxText)
	}
	return state, message
}
