// Package agentui shows the native notifications about the agents and the
// tasks: an agent waits for the user, or it finished, or a task ended.
//
// The daemon decides when there is a notification, and makes its text
// (package internal/notifier). It sends a notification event with shown_by
// "app" while the app reads its events with shows_notifications=true. The
// daemon then shows nothing itself, so the user gets each notification one
// time. The settings of the daemon (notifications.events) select the
// events. The preference "notifications" of the app turns the native
// notifications off.
//
// A notification of a wait goes away when the agent goes on. A click on a
// notification shows the terminal of the sandbox, or the task.
//
// The app shows the approvals itself (package approvalui), so this package
// ignores the notifications of approvals.
//
// The package does not import Wails, so that its tests need no GTK.
package agentui

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify"
	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/pkg/api"
)

const (
	// idPrefix is the start of the ID of each notification of this package.
	idPrefix = "agent-"
	// taskPrefix is the same for the end of a task.
	taskPrefix = "task-"
	// maxShown is the most sandboxes with a notification that shows.
	maxShown = 1000
	// queueSize is the number of events that can wait for the notification
	// server.
	queueSize = 256
	// eventApproval is the notification event of an approval.
	eventApproval = "approval"
	// notifyRate and notifyWindow limit the notifications. The daemon has
	// limits also.
	notifyRate   = 30
	notifyWindow = time.Minute
)

// Options configure a Controller.
type Options struct {
	// Notifier sends the notifications.
	Notifier notify.Notifier
	// Enabled tells if the user wants notifications (the preference). Nil:
	// always.
	Enabled func() bool
	// Open shows the terminal of a sandbox, for a click on a notification.
	// It gets the name of the sandbox. Nil: nothing.
	Open func(sandbox string)
	// OpenTask shows a task, for a click on a notification. It gets the name
	// of the task. Nil: nothing.
	OpenTask func(task string)
	// Logger gets the problems of the controller. Nil: no log.
	Logger *slog.Logger
}

// Controller shows the notifications. HandleEvent never blocks, so the
// event forwarder can call it.
type Controller struct {
	o       Options
	events  chan api.Event
	limiter *notify.Limiter
	// shown has the state of each sandbox whose notification can show.
	// Only the goroutine of Run uses it.
	shown map[string]agentstate.State
}

// New returns a Controller. Call Run to start it.
func New(o Options) *Controller {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Controller{
		o:       o,
		events:  make(chan api.Event, queueSize),
		limiter: notify.NewLimiter(notifyRate, notifyWindow),
		shown:   map[string]agentstate.State{},
	}
}

// HandleEvent takes an event of the daemon.
func (c *Controller) HandleEvent(ev api.Event) {
	switch ev.Type {
	case "notification", "agent.state", "sandbox.state":
	default:
		return
	}
	select {
	case c.events <- ev:
	default:
		c.o.Logger.Info("The app dropped an event, because the notification server is slow.", "type", ev.Type)
	}
}

// HandleAction takes the action of the user on the notification id. It
// returns false for a notification of another part of the app. It runs the
// work on a new goroutine, because it can come from the goroutine of the
// Notifier.
func (c *Controller) HandleAction(id, action string) bool {
	open := c.o.Open
	name, ok := strings.CutPrefix(id, idPrefix)
	if !ok {
		open = c.o.OpenTask
		if name, ok = strings.CutPrefix(id, taskPrefix); !ok {
			return false
		}
	}
	if action == notify.ActionDefault && open != nil {
		go open(name)
	}
	return true
}

// Run shows the notifications until ctx ends.
func (c *Controller) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-c.events:
			c.handle(ev)
		}
	}
}

func (c *Controller) handle(ev api.Event) {
	if task, _ := ev.Data["task"].(string); ev.Type == "notification" && ev.Sandbox == nil && validName(task) {
		c.show(taskPrefix+task, ev.Data)
		return
	}
	if ev.Sandbox == nil || !validName(*ev.Sandbox) {
		return
	}
	name := *ev.Sandbox
	switch ev.Type {
	case "notification":
		if event, sent := c.show(idPrefix+name, ev.Data); sent && len(c.shown) < maxShown {
			c.shown[name] = agentstate.State(event)
		}
	case "agent.state":
		// A wait ends with a state that is not a wait: the agent can tell
		// the type of its wait later. The end of a task still shows when
		// the agent then becomes idle by itself.
		s, _ := ev.Data["state"].(string)
		state := agentstate.State(s)
		old, ok := c.shown[name]
		switch {
		case !ok || old == state || old.Waiting() && state.Waiting():
		case old.Waiting() || state != agentstate.Idle:
			c.remove(name)
		}
	case "sandbox.state":
		state, _ := ev.Data["state"].(string)
		if state == string(api.SandboxStateRunning) {
			return
		}
		if old, ok := c.shown[name]; ok && old.Waiting() {
			c.remove(name)
		}
	}
}

// show shows the notification of a notification event with an ID. It returns
// the event, and tells if it sent the notification.
func (c *Controller) show(id string, data map[string]any) (event string, sent bool) {
	event, _ = data["event"].(string)
	shownBy, _ := data["shown_by"].(string)
	if shownBy != string(api.NotificationInfoShownByApp) || event == eventApproval {
		return event, false
	}
	if c.o.Enabled != nil && !c.o.Enabled() {
		return event, false
	}
	title, _ := data["title"].(string)
	message, _ := data["message"].(string)
	n := notify.Notification{
		ID:    id,
		Title: notify.Text(title, notify.MaxTitle, false),
		Body:  notify.Text(message, notify.MaxMessage, c.o.Notifier.Markup()),
	}
	if n.Title == "" || !c.limiter.Allow(time.Now()) {
		return event, false
	}
	if err := c.o.Notifier.Send(n); err != nil {
		c.o.Logger.Info("The app cannot send a notification.", "error", security.CleanText(err.Error(), 300))
		return event, false
	}
	return event, true
}

func (c *Controller) remove(name string) {
	delete(c.shown, name)
	if err := c.o.Notifier.Remove(idPrefix + name); err != nil {
		c.o.Logger.Info("The app cannot remove a notification.", "error", security.CleanText(err.Error(), 300))
	}
}

// validName tells if a sandbox name is safe in a notification ID and in a
// route: the characters of a sandbox name only.
func validName(s string) bool {
	if s == "" || len(s) > notify.MaxName {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}
