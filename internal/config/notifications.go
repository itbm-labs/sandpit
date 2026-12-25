package config

import (
	"fmt"
	"slices"
	"strings"
)

// Notifications configures the notifications about the agents: when an
// agent needs the user, or when it finished.
type Notifications struct {
	// Desktop is NotifyAuto or NotifyOff. With NotifyAuto, the desktop app
	// shows the notifications while it runs, else the daemon shows them on
	// the desktop of the user. Empty means NotifyAuto.
	Desktop string `yaml:"desktop,omitempty" json:"desktop,omitempty"`
	// Terminal is NotifyAuto, NotifyOn or NotifyOff. A terminal that is
	// attached to the agent can show a notification. With NotifyAuto, it
	// does so only when the desktop does not show it. Empty means
	// NotifyAuto.
	Terminal string `yaml:"terminal,omitempty" json:"terminal,omitempty"`
	// Events are the events that cause a notification. Nil means
	// DefaultNotifyEvents. An empty list turns the notifications off.
	Events []string `yaml:"events,omitempty" json:"events,omitempty"`
}

// The values of Notifications.Desktop and Notifications.Terminal.
const (
	NotifyAuto = "auto"
	NotifyOn   = "on"
	NotifyOff  = "off"
)

// The values of Notifications.Events. Most of them are the states of
// package agentstate.
const (
	NotifyWaitingPermission = "waiting-permission"
	NotifyWaitingInput      = "waiting-input"
	NotifyFinished          = "finished"
	NotifyFailed            = "failed"
	NotifyIdle              = "idle"
	// NotifyApproval is a request of a sandbox that waits for an approval
	// of the user on the host.
	NotifyApproval = "approval"
)

// NotifyEvents returns each value of Notifications.Events.
func NotifyEvents() []string {
	return []string{NotifyWaitingPermission, NotifyWaitingInput, NotifyFinished, NotifyFailed, NotifyIdle, NotifyApproval}
}

// DefaultNotifyEvents returns the events when the settings have none.
// NotifyIdle is not one of them, because it is often a guess.
func DefaultNotifyEvents() []string {
	return []string{NotifyWaitingPermission, NotifyWaitingInput, NotifyFinished, NotifyFailed, NotifyApproval}
}

// withDefaults returns n with the default of each key that it does not set.
func (n Notifications) withDefaults() Notifications {
	if n.Desktop == "" {
		n.Desktop = NotifyAuto
	}
	if n.Terminal == "" {
		n.Terminal = NotifyAuto
	}
	if n.Events == nil {
		n.Events = DefaultNotifyEvents()
	}
	return n
}

// Wants tells if the event causes a notification.
func (n Notifications) Wants(event string) bool {
	if n.Events == nil {
		return slices.Contains(DefaultNotifyEvents(), event)
	}
	return slices.Contains(n.Events, event)
}

// DesktopOn tells if notifications go to the desktop.
func (n Notifications) DesktopOn() bool { return n.Desktop != NotifyOff }

// TerminalMode returns Terminal with its default.
func (n Notifications) TerminalMode() string {
	if n.Terminal == "" {
		return NotifyAuto
	}
	return n.Terminal
}

// AgentHooksEnabled tells if the guest agent writes the hook files of the
// agent programs.
func (s Settings) AgentHooksEnabled() bool { return s.AgentHooks == nil || *s.AgentHooks }

func (n Notifications) validate() error {
	switch n.Desktop {
	case "", NotifyAuto, NotifyOff:
	default:
		return fmt.Errorf("notifications.desktop must be %s or %s, not %q", NotifyAuto, NotifyOff, shortText(n.Desktop))
	}
	switch n.Terminal {
	case "", NotifyAuto, NotifyOn, NotifyOff:
	default:
		return fmt.Errorf("notifications.terminal must be %s, %s or %s, not %q", NotifyAuto, NotifyOn, NotifyOff, shortText(n.Terminal))
	}
	for i, e := range n.Events {
		if !slices.Contains(NotifyEvents(), e) {
			return fmt.Errorf("notifications.events[%d] must be one of %s, not %q", i, strings.Join(NotifyEvents(), ", "), shortText(e))
		}
	}
	return nil
}
