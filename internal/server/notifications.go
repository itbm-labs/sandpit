package server

import (
	"context"
	"net/http"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The state of the agents and the notifications about them.

// NotificationService makes the notifications about the agents.
// *notifier.Notifier implements it.
type NotificationService interface {
	// AddApp tells that a client shows the notifications on the desktop
	// of the user until it calls release.
	AddApp() (release func())
	// Info tells which program shows the next notification: app, desktop
	// or none. For none, reason tells why.
	Info(ctx context.Context) (shownBy, reason string)
}

// apiAgentStatus converts the state of an agent. Nil gives nil.
func apiAgentStatus(st *agentstate.Status) *api.AgentStatus {
	if st == nil {
		return nil
	}
	return &api.AgentStatus{
		State:   api.AgentState(st.State),
		Since:   st.Since.UTC(),
		Source:  api.AgentStatusSource(st.Source),
		Guess:   st.Guess,
		Message: ptrIf(st.Message),
	}
}

func (s *server) fillSystemInfoNotifications(info *api.SystemInfo, r *http.Request) {
	if s.opts.Notifications == nil {
		return
	}
	shownBy, reason := s.opts.Notifications.Info(r.Context())
	out := &api.NotificationInfo{ShownBy: api.NotificationInfoShownBy(shownBy), Reason: ptrIf(reason), Events: []string{}}
	set := s.opts.Settings.Get().Notifications
	for _, e := range config.NotifyEvents() {
		if set.Wants(e) {
			out.Events = append(out.Events, e)
		}
	}
	info.Notifications = out
}
