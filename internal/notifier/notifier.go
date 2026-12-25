// Package notifier tells the user when an agent needs them, and when a task
// ended.
//
// A Notifier reads the event bus of the daemon. It makes a notification
// when the agent of a sandbox comes to a state that the user selected
// (notifications.events in the settings), and when a request of a sandbox
// waits for an approval. It does not repeat itself:
//
//   - It waits a short time first. An agent that goes on by itself in this
//     time makes no notification.
//   - A permission request gives no notification while a hook of the user can
//     still allow the tool call (agentstate.Status.Pending).
//   - One occurrence of a state (agentstate.Status.Seq) gives at most one
//     notification, also after a restart of the daemon.
//   - When the user is at the terminal of the agent, the end of a task
//     gives no notification, and a wait gives one only after the user went
//     away.
//   - A sandbox, and all sandboxes together, have a limit for each minute.
//
// One program shows a notification: the desktop app when it is connected
// (AddApp), else the daemon (package hostnotify). For each notification,
// the Notifier publishes an events.TypeNotification event. An attached
// terminal and the event sinks use the event. Then it runs the hooks.notify
// programs of the settings.
//
// The desktop notification goes away when the wait ends.
//
// The end of a task (package tasks) gives one notification for all its
// attempts (TaskEnded), with the event finished or failed. No terminal is
// attached to a task, so only a desktop and the hooks.notify programs show it.
package notifier

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/hostnotify"
)

const (
	// defaultDelay is the time between a state and its notification.
	defaultDelay = time.Second
	// defaultRecheck is the time between two looks at a user who is at the
	// terminal of an agent that waits.
	defaultRecheck = 2 * time.Second
	// oldState is the age of a state that the user knows when the daemon
	// starts.
	oldState = time.Minute
	// sameState is the largest difference of the start times of one
	// occurrence of a state.
	sameState = 5 * time.Second
	// limitWindow is the time of the limits below.
	limitWindow = time.Minute
	// maxPerSandbox and maxTotal limit the notifications of one sandbox
	// and of all sandboxes. A program in a sandbox can change its state in
	// a loop.
	maxPerSandbox = 6
	maxTotal      = 30
	// desktopRetry is the wait after a desktop that does not show a
	// notification.
	desktopRetry = 30 * time.Second
	// eventBuffer is the number of events that can wait for the Notifier.
	eventBuffer = 4096
	// taskBuffer is the number of ends of tasks that can wait for it.
	taskBuffer = 64
)

// Sandboxes is the part of the sandbox manager that a Notifier uses.
// *sandbox.Manager implements it.
type Sandboxes interface {
	// AgentStatus returns what the agent of a running sandbox does now.
	AgentStatus(name string) (agentstate.Status, bool)
	// AgentInUse tells if a user is at a terminal of the agent.
	AgentInUse(name string) bool
	// NotifyHooks runs the hooks.notify programs in the background.
	NotifyHooks(name, event, title, message string)
	// NotifyTaskHooks does the same for a task. repository is the folder of
	// its Git repository.
	NotifyTaskHooks(task, repository, event, title, message string)
}

// Task is a task that ended.
type Task struct {
	Name, Repository string
	// Attempts is the number of the attempts, and Succeeded the number of
	// those whose agent succeeded.
	Attempts, Succeeded int
	// Check tells that the task has a check command. Passed is the number of
	// the attempts that passed it.
	Check  bool
	Passed int
}

// Options configure a Notifier.
type Options struct {
	Bus       *events.Bus
	Sandboxes Sandboxes
	// Settings returns the notification settings now.
	Settings func() config.Notifications
	// Desktop shows notifications on the desktop of the host.
	Desktop hostnotify.Notifier
	// File keeps the last notifications over a restart of the daemon
	// (known.go). Empty means no file.
	File   string
	Logger *slog.Logger

	// Tests change these times.
	delay, recheck time.Duration
}

// Notifier makes the notifications. Use New.
type Notifier struct {
	o     Options
	apps  atomic.Int64
	tasks chan Task

	// Only the goroutine of Run uses the fields below.
	boxes     map[string]*box
	times     []time.Time // the notifications of the last limitWindow
	retryAt   time.Time   // the next use of a desktop that failed
	toldNoGUI bool
	known     map[string]knownState
	toldFile  bool // the log has an error of the file
}

// box is what the Notifier knows about one sandbox.
type box struct {
	agent string
	seen  bool // the Notifier had a state of the agent
	// last is the last state that needs no notification any more.
	last agentstate.Status
	// next is the state that gets a notification at due.
	next agentstate.Status
	due  time.Time
	// shown is the state of the desktop notification that shows.
	shown agentstate.Status

	// waiting are the approvals that wait. The value is the text for the
	// user, or "" after the notification.
	waiting       map[string]string
	approvalDue   time.Time
	approvalShown bool

	times []time.Time
}

// New returns a Notifier. Call Run to start it.
func New(o Options) *Notifier {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.delay <= 0 {
		o.delay = defaultDelay
	}
	if o.recheck <= 0 {
		o.recheck = defaultRecheck
	}
	n := &Notifier{o: o, boxes: map[string]*box{}, tasks: make(chan Task, taskBuffer)}
	if o.File != "" {
		var err error
		n.known, err = readKnown(o.File)
		n.fileError(err)
	}
	return n
}

// AddApp tells that a client shows the notifications on the desktop of the
// user until it calls release. Only the first call of release counts.
func (n *Notifier) AddApp() (release func()) {
	n.apps.Add(1)
	var once sync.Once
	return func() { once.Do(func() { n.apps.Add(-1) }) }
}

// TaskEnded tells the user that a task ended. It does not block.
func (n *Notifier) TaskEnded(t Task) {
	select {
	case n.tasks <- t:
	default:
		n.o.Logger.Info("too many tasks ended, so one gives no notification", "task", t.Name)
	}
}

// Info tells which program shows the next notification: events.ShownByApp,
// events.ShownByDesktop or events.ShownByNone. For the last one, reason
// tells why.
func (n *Notifier) Info(ctx context.Context) (shownBy, reason string) {
	switch {
	case !n.o.Settings().DesktopOn():
		return events.ShownByNone, "The key notifications.desktop is off in the settings."
	case n.apps.Load() > 0:
		return events.ShownByApp, ""
	}
	if err := n.o.Desktop.Check(ctx); err != nil {
		return events.ShownByNone, sentence(err.Error())
	}
	return events.ShownByDesktop, ""
}

// Run makes the notifications until ctx ends.
func (n *Notifier) Run(ctx context.Context) {
	sub := n.o.Bus.SubscribeBuffered(events.Filter{
		Types: []string{events.TypeAgentState, events.TypeSandboxState, events.TypeApprovalRequested, events.TypeApprovalResolved},
		// The daemon can have events before this call: get them all.
		AfterSeq: 1,
	}, eventBuffer)
	defer sub.Close()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			n.removeAll()
			return
		case e, ok := <-sub.C:
			if !ok {
				return
			}
			n.handle(ctx, e, time.Now())
		case t := <-n.tasks:
			n.taskEnded(ctx, t, time.Now())
		case <-timer.C:
			n.tick(ctx, time.Now())
		}
		wait := time.Hour
		if at := n.nextDue(); !at.IsZero() {
			wait = max(time.Until(at), 0)
		}
		timer.Reset(wait)
	}
}

func (n *Notifier) handle(ctx context.Context, e events.Event, now time.Time) {
	if e.Sandbox == "" {
		return
	}
	b := n.boxes[e.Sandbox]
	if b == nil {
		b = &box{waiting: map[string]string{}}
		n.boxes[e.Sandbox] = b
	}
	switch d := e.Data.(type) {
	case events.AgentStateEvent:
		b.agent = d.Agent
		n.look(ctx, e.Sandbox, b, now)
	case approvals.Pending:
		n.approval(ctx, e.Type, d, b, now)
	default: // a sandbox.state event
		if _, ok := n.o.Sandboxes.AgentStatus(e.Sandbox); !ok {
			n.clear(ctx, e.Sandbox, b)
		}
	}
	if !b.seen && len(b.waiting) == 0 {
		delete(n.boxes, e.Sandbox)
	}
}

// clear forgets the agent of a sandbox that does not run.
func (n *Notifier) clear(ctx context.Context, name string, b *box) {
	if b.shown.Seq != 0 {
		n.remove(ctx, agentID(name))
	}
	b.seen, b.due = false, time.Time{}
	b.last, b.next, b.shown = agentstate.Status{}, agentstate.Status{}, agentstate.Status{}
	delete(n.known, name)
}

// look reads the state of the agent, and plans a notification when it is
// new for the user.
func (n *Notifier) look(ctx context.Context, name string, b *box, now time.Time) {
	st, ok := n.o.Sandboxes.AgentStatus(name)
	if !ok {
		n.clear(ctx, name, b)
		return
	}
	first := !b.seen
	b.seen = true
	if b.shown.State.Waiting() && st.State.Waiting() && sameNumber(b.shown, st) {
		b.shown = st // the agent told the type of the wait later
	}
	if b.shown.Seq != 0 && !same(b.shown, st) && (b.shown.State.Waiting() || st.State != agentstate.Idle) {
		// The user came back. The end of a task still shows when the
		// agent then becomes idle by itself.
		n.remove(ctx, agentID(name))
		b.shown = agentstate.Status{}
	}
	b.due = time.Time{}
	if first {
		if k, ok := n.known[name]; ok {
			b.last = agentstate.Status{State: k.State, Since: k.Since, Seq: k.Seq}
		}
		if now.Sub(st.Since) > oldState {
			b.last = st
			return
		}
	}
	if st.Pending() || !isNew(b.last, st) || !n.o.Settings().Wants(string(st.State)) {
		return
	}
	b.next, b.due = st, now.Add(n.o.delay)
}

// same tells if a and b are the same occurrence of a state.
func same(a, b agentstate.Status) bool { return a.State == b.State && sameNumber(a, b) }

// sameNumber is same for a state that can have another type now.
func sameNumber(a, b agentstate.Status) bool {
	return a.Seq == b.Seq && a.Since.Sub(b.Since).Abs() < sameState
}

// isNew tells if st came after last. The numbers start again when the
// sandbox starts again. A wait that comes back after a wrong guess has its
// old number and its old time.
func isNew(last, st agentstate.Status) bool {
	return st.Seq > last.Seq || st.Since.Sub(last.Since) >= sameState
}

func (n *Notifier) approval(ctx context.Context, typ string, p approvals.Pending, b *box, now time.Time) {
	if typ == events.TypeApprovalResolved {
		delete(b.waiting, p.ID)
		if len(b.waiting) == 0 {
			b.approvalDue = time.Time{}
			if b.approvalShown {
				n.remove(ctx, approvalID(p.Sandbox))
				b.approvalShown = false
			}
		}
		return
	}
	if !n.o.Settings().Wants(config.NotifyApproval) {
		return
	}
	b.waiting[p.ID] = approvalText(p)
	if b.approvalDue.IsZero() {
		b.approvalDue = now.Add(n.o.delay)
	}
}

// approvalText tells what waits for the user. The host comes from the
// guest.
func approvalText(p approvals.Pending) string {
	host := agentstate.CleanMessage(p.Host)
	switch {
	case p.Kind == approvals.KindSSHSign:
		return "A signature with your SSH key"
	case p.Kind == approvals.KindKit:
		return "New permissions for its kits"
	case p.Kind == approvals.KindBrowser && host == "" && p.Browser != nil:
		host = agentstate.CleanMessage(p.Browser.Host)
		fallthrough
	case p.Kind == approvals.KindBrowser:
		return "Open a page of " + host + " in your browser"
	case host == "":
		return "Network access"
	}
	return "Network access to " + host
}

// nextDue returns the time of the next notification, or zero.
func (n *Notifier) nextDue() time.Time {
	var at time.Time
	for _, b := range n.boxes {
		for _, t := range []time.Time{b.due, b.approvalDue} {
			if !t.IsZero() && (at.IsZero() || t.Before(at)) {
				at = t
			}
		}
	}
	return at
}

func (n *Notifier) tick(ctx context.Context, now time.Time) {
	for name, b := range n.boxes {
		if !b.due.IsZero() && !now.Before(b.due) {
			n.agentDue(ctx, name, b, now)
		}
		if !b.approvalDue.IsZero() && !now.Before(b.approvalDue) {
			n.approvalsDue(ctx, name, b, now)
		}
	}
}

func (n *Notifier) agentDue(ctx context.Context, name string, b *box, now time.Time) {
	b.due = time.Time{}
	st, ok := n.o.Sandboxes.AgentStatus(name)
	if !ok || !same(st, b.next) {
		return // the event of the change comes, or it was here
	}
	if n.o.Sandboxes.AgentInUse(name) {
		if st.State.Waiting() {
			b.due = now.Add(n.o.recheck)
		} else {
			n.know(name, b, st, now)
		}
		return
	}
	n.know(name, b, st, now)
	title, body := agentText(name, b.agent, st)
	if n.tell(ctx, b, agentID(name), events.NotificationEvent{Sandbox: name, Agent: b.agent, Event: string(st.State), Title: title, Message: body}, "", now) {
		b.shown = st
	}
}

// agentText returns the title and the message for a state.
func agentText(name, agent string, st agentstate.Status) (title, body string) {
	switch st.State {
	case agentstate.WaitingPermission:
		title = name + " waits for your permission"
	case agentstate.WaitingInput:
		title = name + " waits for your answer"
		if st.Guess {
			title = name + " wants your attention"
		}
	case agentstate.Finished:
		title = name + " finished"
	case agentstate.Failed:
		title = name + " failed"
	default:
		title = name + " is " + st.State.Label()
	}
	if body = st.Message; body == "" && agent != "" {
		body = "Agent: " + agent
	}
	return title, body
}

func (n *Notifier) approvalsDue(ctx context.Context, name string, b *box, now time.Time) {
	b.approvalDue = time.Time{}
	fresh := ""
	for id, text := range b.waiting {
		if text != "" {
			fresh, b.waiting[id] = text, ""
		}
	}
	if fresh == "" {
		return
	}
	title := name + " asks for your approval"
	if c := len(b.waiting); c > 1 {
		title, fresh = fmt.Sprintf("%s asks for %d approvals", name, c), ""
	}
	if n.tell(ctx, b, approvalID(name), events.NotificationEvent{Sandbox: name, Agent: b.agent, Event: config.NotifyApproval, Title: title, Message: fresh}, "", now) {
		b.approvalShown = true
	}
}

func (n *Notifier) taskEnded(ctx context.Context, t Task, now time.Time) {
	event, title := config.NotifyFinished, "Task "+t.Name+" finished"
	if t.Succeeded == 0 {
		event, title = config.NotifyFailed, "Task "+t.Name+" failed"
	}
	if !n.o.Settings().Wants(event) {
		return
	}
	body := fmt.Sprintf("%d of %d attempts succeeded", t.Succeeded, t.Attempts)
	if t.Attempts == 1 {
		body = fmt.Sprintf("%d of 1 attempt succeeded", t.Succeeded)
	}
	if t.Check && t.Succeeded > 0 {
		body += fmt.Sprintf(", and %d passed the check", t.Passed)
	}
	n.tell(ctx, nil, "task."+t.Name, events.NotificationEvent{Task: t.Name, Event: event, Title: title, Message: body}, t.Repository, now)
}

// tell shows a notification and publishes its event. It tells if the
// daemon showed it on the desktop, so that it must remove it later. For a
// task, b is nil, and repository is the folder of its repository.
func (n *Notifier) tell(ctx context.Context, b *box, id string, ev events.NotificationEvent, repository string, now time.Time) bool {
	if b != nil && !allow(&b.times, maxPerSandbox, now) || !allow(&n.times, maxTotal, now) {
		n.o.Logger.Debug("too many notifications in one minute", "sandbox", ev.Sandbox, "task", ev.Task, "event", ev.Event)
		return false
	}
	if b != nil {
		b.times = append(b.times, now)
	}
	n.times = append(n.times, now)
	set := n.o.Settings()
	ev.ShownBy = events.ShownByNone
	if set.DesktopOn() {
		if n.apps.Load() > 0 {
			ev.ShownBy = events.ShownByApp
		} else if n.showDesktop(ctx, hostnotify.Notification{ID: id, Title: ev.Title, Body: ev.Message}, now) {
			ev.ShownBy = events.ShownByDesktop
		}
	}
	switch mode := set.TerminalMode(); {
	case ev.Task != "": // no terminal is attached to a task
	case mode == config.NotifyOn:
		ev.Terminal = true
	case mode == config.NotifyAuto:
		ev.Terminal = ev.ShownBy == events.ShownByNone
	}
	n.o.Logger.Debug("notification", "sandbox", ev.Sandbox, "task", ev.Task, "event", ev.Event, "shown_by", ev.ShownBy, "terminal", ev.Terminal)
	n.o.Bus.Publish(events.Event{Type: events.TypeNotification, Sandbox: ev.Sandbox, Data: ev})
	if ev.Task != "" {
		n.o.Sandboxes.NotifyTaskHooks(ev.Task, repository, ev.Event, ev.Title, ev.Message)
	} else {
		n.o.Sandboxes.NotifyHooks(ev.Sandbox, ev.Event, ev.Title, ev.Message)
	}
	return ev.ShownBy == events.ShownByDesktop
}

// allow drops the old times, and tells if one more is within the limit.
func allow(times *[]time.Time, limit int, now time.Time) bool {
	t := *times
	for len(t) > 0 && now.Sub(t[0]) >= limitWindow {
		t = t[1:]
	}
	*times = t
	return len(t) < limit
}

func (n *Notifier) showDesktop(ctx context.Context, m hostnotify.Notification, now time.Time) bool {
	if now.Before(n.retryAt) {
		return false
	}
	err := n.o.Desktop.Show(ctx, m)
	if err == nil {
		n.toldNoGUI = false
		return true
	}
	n.retryAt = now.Add(desktopRetry)
	if !n.toldNoGUI {
		n.toldNoGUI = true
		n.o.Logger.Info("the desktop shows no notifications", "reason", err)
	}
	return false
}

func (n *Notifier) remove(ctx context.Context, id string) {
	if err := n.o.Desktop.Remove(ctx, id); err != nil {
		n.o.Logger.Debug("cannot remove a notification", "id", id, "err", err)
	}
}

// removeAll removes the notifications of a wait, because the daemon stops.
func (n *Notifier) removeAll() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for name, b := range n.boxes {
		if b.shown.State.Waiting() {
			n.remove(ctx, agentID(name))
		}
		if b.approvalShown {
			n.remove(ctx, approvalID(name))
		}
	}
}

func agentID(sandbox string) string    { return "agent." + sandbox }
func approvalID(sandbox string) string { return "approval." + sandbox }
