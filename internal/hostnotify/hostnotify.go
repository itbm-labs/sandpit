// Package hostnotify shows notifications on the desktop of the host. The
// daemon uses it while the desktop app of Sandpit does not run.
//
//   - Linux and the BSDs: the notification server of the desktop
//     (org.freedesktop.Notifications) on the D-Bus session bus. The daemon
//     finds the bus as a systemd user service and as a program of a
//     terminal. It never starts a bus.
//   - macOS: the program terminal-notifier, when it is installed. macOS
//     shows a notification only for a program in an application bundle.
//     The daemon has no bundle, and macOS drops the notifications of
//     "osascript" from a launchd agent with no error, so the daemon does
//     not use osascript.
//   - Windows: none. The desktop app shows the notifications.
//
// The text of a notification can hold clean guest data in one line (see
// agentstate.CleanMessage). A Notifier escapes it for its server.
package hostnotify

import (
	"context"
	"errors"
	"time"
)

// Notification is one notification.
type Notification struct {
	// ID identifies the notification in the daemon. A new notification
	// with the same ID replaces the old one.
	ID string
	// Title and Body are plain text in one line.
	Title string
	Body  string
}

// Notifier shows and removes notifications. Its methods are safe for
// concurrent use. Each call takes at most callTimeout.
type Notifier interface {
	// Show shows a notification. The error tells why no desktop shows it.
	Show(ctx context.Context, n Notification) error
	// Remove removes the notification with the ID, if it shows.
	Remove(ctx context.Context, id string) error
	// Check tells if Show can show a notification now. The error has a
	// text for the user.
	Check(ctx context.Context) error
	// Close ends the use of the Notifier.
	Close() error
}

// callTimeout limits one call to the notification server.
const callTimeout = 3 * time.Second

// New returns the Notifier of this operating system.
func New() Notifier { return newNotifier() }

var errNoTitle = errors.New("the notification has no title")
