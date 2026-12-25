package clienttest

import (
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// SetAgentState sets the agent status of the sandbox with the name or the
// ID key, and publishes the agent.state event of the change, as the daemon
// does. A status with a zero Since starts now. It returns false when there
// is no such sandbox.
func (s *Server) SetAgentState(key string, st api.AgentStatus) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(key)
	if sb == nil {
		return false
	}
	if st.Since.IsZero() {
		st.Since = time.Now().UTC()
	}
	if st.Source == "" {
		st.Source = api.AgentStatusSourceHook
	}
	data := map[string]any{
		"sandbox": sb.Name, "agent": sb.Agent, "state": string(st.State), "since": st.Since,
		"source": string(st.Source), "guess": st.Guess,
	}
	if sb.AgentStatus != nil {
		data["previous"] = string(sb.AgentStatus.State)
	}
	if st.Message != nil {
		data["message"] = *st.Message
	}
	// GetSandbox encodes the sandbox under the lock, so a new value is safe.
	sb.AgentStatus = &st
	s.publish("agent.state", sb.Name, data)
	return true
}

// NotificationStreams returns the number of the open event streams with
// shows_notifications=true. The daemon shows no desktop notification while
// there is one.
func (s *Server) NotificationStreams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.showStreams
}
