package config

import (
	"slices"
	"testing"
)

func TestNotificationKeys(t *testing.T) {
	runKeyCases(t, []keyCase{
		{"defaults", "", func(s Settings) bool {
			n := s.Notifications
			return s.AgentHooksEnabled() && n.DesktopOn() && n.TerminalMode() == NotifyAuto &&
				n.Wants(NotifyWaitingPermission) && n.Wants(NotifyWaitingInput) && n.Wants(NotifyFinished) && n.Wants(NotifyFailed) && n.Wants(NotifyApproval) &&
				!n.Wants(NotifyIdle) && !n.Wants("working")
		}, ""},
		{"all keys", "agent_hooks: false\nnotifications:\n  desktop: \"off\"\n  terminal: \"on\"\n  events: [idle, failed]\n", func(s Settings) bool {
			n := s.Notifications
			return !s.AgentHooksEnabled() && !n.DesktopOn() && n.TerminalMode() == NotifyOn && n.Wants(NotifyIdle) && !n.Wants(NotifyFinished)
		}, ""},
		// YAML 1.1 reads a plain off as false. A user writes it with no quotes.
		{"plain words", "notifications:\n  desktop: off\n  terminal: on\n", func(s Settings) bool {
			return !s.Notifications.DesktopOn() && s.Notifications.TerminalMode() == NotifyOn
		}, ""},
		{"no events", "notifications:\n  events: []\n", func(s Settings) bool {
			return !slices.ContainsFunc(NotifyEvents(), s.Notifications.Wants)
		}, ""},
		{"notify hook", "hooks:\n  notify: [" + absPath("/usr/local/bin/n") + "]\n", func(s Settings) bool { return s.Hooks.Notify[0] == absPath("/usr/local/bin/n") }, ""},
		{"bad desktop", "notifications:\n  desktop: always\n", nil, `notifications.desktop must be auto or off, not "always"`},
		{"bad terminal", "notifications:\n  terminal: bell\n", nil, `notifications.terminal must be auto, on or off, not "bell"`},
		{"bad event", "notifications:\n  events: [finished, starting]\n", nil, `notifications.events[1] must be one of waiting-permission, waiting-input, finished, failed, idle, approval, not "starting"`},
		{"relative notify hook", "hooks:\n  notify: [n.sh]\n", nil, `hooks.notify[0] must be the absolute path of a program`},
	})
}
