// Package notify sends the native notifications of the desktop app, and
// makes their text safe.
//
// The text of a notification holds data from the daemon and from guests:
// sandbox names, host names, paths and commands. Text cleans each of these
// values: it replaces control characters and bidi controls with spaces and
// cuts the value to a maximum length. Some notification servers on Linux
// read the body as simple markup (the "body-markup" capability). For these
// servers, Text also escapes "&", "<" and ">", so that guest text cannot
// add a link or an image to a notification.
//
// A Notifier sends and removes notifications. DBus is the Notifier of
// Linux: it talks to the notification server of the desktop
// (org.freedesktop.Notifications) on the session bus. Package app gives
// macOS and Windows a Notifier that uses the Wails notification service.
//
// A notification can have actions (buttons). The approval notifications
// of the app have only the actions ActionAllowOnce and ActionDeny, because
// a wider scope needs the approval window. A click on the body of a
// notification gives ActionDefault.
//
// Limiter limits the number of notifications in a time window, so that a
// sandbox that makes many requests cannot fill the screen.
package notify

import (
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// The actions of the approval notifications.
const (
	// ActionDefault is the action of a click on the body of a
	// notification. The app then shows the approval window.
	ActionDefault = "default"
	// ActionAllowOnce allows the request once.
	ActionAllowOnce = "allow-once"
	// ActionDeny denies the request.
	ActionDeny = "deny"
)

// Length limits of the values in a notification, in bytes.
const (
	// MaxTitle is the longest title.
	MaxTitle = 120
	// MaxBody is the longest body.
	MaxBody = 1000
	// MaxName is the longest sandbox name or service name.
	MaxName = 64
	// MaxHost is the longest host name (the longest DNS name).
	MaxHost = 253
	// MaxCommand is the longest command of a guest process.
	MaxCommand = 200
	// MaxPath is the longest path of a URL.
	MaxPath = 200
	// MaxMessage is the longest message of an alert.
	MaxMessage = 400
	// maxID is the longest notification ID.
	maxID = 128
	// maxActions is the most actions of one notification.
	maxActions = 4
	// maxActionLabel is the longest label of an action.
	maxActionLabel = 40
)

// cut is the text that Text adds when it cuts a value.
const cut = "..."

// Notification is one native notification.
type Notification struct {
	// ID identifies the notification in the app, for example
	// "approval-ap-1". A new notification with the ID of a notification
	// that shows replaces it.
	ID string
	// Title is the first line. It is plain text.
	Title string
	// Body is the text under the title. Each value in it must come from
	// Text with the markup flag of the Notifier.
	Body string
	// Actions are the buttons of the notification, at most four. A
	// notification server that has no actions shows none of them.
	Actions []Action
	// Urgent asks the server to keep the notification on the screen until
	// the user acts on it.
	Urgent bool
}

// Action is a button of a notification.
type Action struct {
	// ID is the action that the Notifier reports when the user selects
	// the button, for example ActionAllowOnce.
	ID string
	// Label is the text of the button.
	Label string
}

// Notifier sends and removes native notifications. Its methods are safe
// for concurrent use.
type Notifier interface {
	// Send shows a notification, or replaces the notification with the
	// same ID.
	Send(n Notification) error
	// Remove removes the notification with the ID, if it shows.
	Remove(id string) error
	// OnAction sets the function that gets the action of the user: the ID
	// of the notification and the ID of the action. The function runs on a
	// goroutine of the Notifier and must not block.
	OnAction(fn func(id, action string))
	// Markup tells that the server reads the body as markup. Then each
	// value in a body must come from Text with markup set.
	Markup() bool
	// Close ends the use of the Notifier.
	Close() error
}

// Text makes a value from the daemon or a guest safe for a notification.
// It replaces control characters (also line feeds and tabs), bidi
// controls, line and paragraph separators and bad UTF-8 with spaces. It
// removes the spaces at the start and the end. When the value has more
// than max bytes, Text cuts it and adds "...". When markup is set, Text
// escapes "&", "<" and ">" as "&amp;", "&lt;" and "&gt;". The escapes
// count against max, and Text never cuts an escape. The result has at
// most max+3 bytes.
func Text(s string, max int, markup bool) string {
	if max < 0 {
		max = 0
	}
	s = strings.TrimSpace(s)
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		piece := ""
		switch {
		case r == utf8.RuneError && size <= 1, unsafeRune(r):
			piece = " "
		case markup && r == '&':
			piece = "&amp;"
		case markup && r == '<':
			piece = "&lt;"
		case markup && r == '>':
			piece = "&gt;"
		default:
			piece = string(r)
		}
		if b.Len()+len(piece) > max {
			return strings.TrimSpace(b.String()) + cut
		}
		b.WriteString(piece)
	}
	return strings.TrimSpace(b.String())
}

// unsafeRune tells if Text replaces r with a space.
func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r)
}

// capBody cuts a body that has more than max bytes, and adds "...". It
// cuts at the start of a UTF-8 sequence, and before an escape ("&...;")
// that the cut would break.
func capBody(s string, max int) string {
	if len(s) <= max {
		return s
	}
	at := max
	for at > 0 && !utf8.RuneStart(s[at]) {
		at--
	}
	s = s[:at]
	if i := strings.LastIndexByte(s, '&'); i >= 0 && !strings.Contains(s[i:], ";") {
		s = s[:i]
	}
	return s + cut
}

// checkID checks a notification ID. IDs come from the app, never from the
// daemon, but the check keeps a bad ID out of the server.
func checkID(id string) bool {
	if id == "" || len(id) > maxID {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// cleanActions returns the actions with a valid ID and a clean label, at
// most maxActions of them.
func cleanActions(in []Action) []Action {
	out := make([]Action, 0, len(in))
	for _, a := range in {
		if len(out) == maxActions {
			break
		}
		if !checkID(a.ID) {
			continue
		}
		label := Text(a.Label, maxActionLabel, false)
		if label == "" {
			continue
		}
		out = append(out, Action{ID: a.ID, Label: label})
	}
	return out
}

// Limiter allows at most a number of events in a sliding time window. It
// is safe for concurrent use.
type Limiter struct {
	max    int
	window time.Duration

	mu    sync.Mutex
	times []time.Time
}

// NewLimiter returns a Limiter that allows max events in each window.
func NewLimiter(max int, window time.Duration) *Limiter {
	if max < 1 {
		max = 1
	}
	return &Limiter{max: max, window: window}
}

// Allow records an event at now, and tells if the event is within the
// limit. An event over the limit is not recorded.
func (l *Limiter) Allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	keep := l.times[:0]
	for _, t := range l.times {
		if now.Sub(t) < l.window {
			keep = append(keep, t)
		}
	}
	l.times = keep
	if len(l.times) >= l.max {
		return false
	}
	l.times = append(l.times, now)
	return true
}
