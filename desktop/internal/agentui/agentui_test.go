package agentui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeNotifier records the notifications that show.
type fakeNotifier struct {
	mu    sync.Mutex
	sent  []notify.Notification
	shown map[string]string
	err   error
}

func (n *fakeNotifier) Send(x notify.Notification) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.err != nil {
		return n.err
	}
	if n.shown == nil {
		n.shown = map[string]string{}
	}
	n.sent = append(n.sent, x)
	n.shown[x.ID] = x.Title
	return nil
}

func (n *fakeNotifier) Remove(id string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.shown, id)
	return nil
}

func (n *fakeNotifier) OnAction(func(id, action string)) {}
func (n *fakeNotifier) Markup() bool                     { return true }
func (n *fakeNotifier) Close() error                     { return nil }

func (n *fakeNotifier) count() (sent, shown int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.sent), len(n.shown)
}

func event(typ, sandbox string, data map[string]any) api.Event {
	return api.Event{Type: typ, Sandbox: &sandbox, Data: data}
}

func note(sandbox, ev, title, message string) api.Event {
	return event("notification", sandbox, map[string]any{"sandbox": sandbox, "event": ev, "title": title, "message": message, "shown_by": "app", "terminal": false})
}

func state(sandbox, s string) api.Event {
	return event("agent.state", sandbox, map[string]any{"sandbox": sandbox, "state": s})
}

func TestShow(t *testing.T) {
	n := &fakeNotifier{}
	c := New(Options{Notifier: n})
	c.handle(note("box", "waiting-permission", "box waits for your permission", "Permission to use <b>Bash</b>\n\u202e&"))
	want := notify.Notification{ID: "agent-box", Title: "box waits for your permission", Body: "Permission to use &lt;b&gt;Bash&lt;/b&gt;  &amp;"}
	if len(n.sent) != 1 || n.sent[0].ID != want.ID || n.sent[0].Title != want.Title || n.sent[0].Body != want.Body || len(n.sent[0].Actions) != 0 {
		t.Fatalf("sent %+v, want %+v", n.sent, want)
	}
	// The user answered.
	c.handle(state("box", "waiting-permission"))
	c.handle(state("other", "working"))
	c.handle(state("box", "waiting-input"))
	if _, shown := n.count(); shown != 1 {
		t.Errorf("%d notifications show, want 1", shown)
	}
	c.handle(state("box", "working"))
	if _, shown := n.count(); shown != 0 {
		t.Errorf("the notification of a wait that ended shows: %v", n.shown)
	}
	// The end of a task shows until the next task.
	c.handle(note("box", "finished", "box finished", ""))
	c.handle(state("box", "finished"))
	c.handle(state("box", "idle"))
	c.handle(event("sandbox.state", "box", map[string]any{"state": "stopped"}))
	if _, shown := n.count(); shown != 1 {
		t.Errorf("the end of the task does not show")
	}
	c.handle(state("box", "working"))
	if _, shown := n.count(); shown != 0 {
		t.Errorf("the end of the last task shows")
	}
	// A sandbox that stops does not wait.
	c.handle(note("box", "waiting-input", "box waits for your answer", ""))
	c.handle(event("sandbox.state", "box", map[string]any{"state": "running"}))
	if _, shown := n.count(); shown != 1 {
		t.Errorf("the wait does not show")
	}
	c.handle(event("sandbox.state", "box", map[string]any{"state": "stopping"}))
	if _, shown := n.count(); shown != 0 {
		t.Errorf("the wait of a stopped sandbox shows")
	}
}

// The end of a task has no sandbox. The states of its sandboxes do not change
// its notification.
func TestTask(t *testing.T) {
	n := &fakeNotifier{}
	opened := make(chan string, 1)
	c := New(Options{Notifier: n, OpenTask: func(name string) { opened <- name }})
	task := api.Event{Type: "notification", Data: map[string]any{"task": "fix", "event": "finished", "title": "Task fix finished", "message": "2 of 3 attempts succeeded", "shown_by": "app"}}
	c.handle(task)
	c.handle(state("fix", "working"))
	if len(n.sent) != 1 || n.sent[0].ID != "task-fix" || n.sent[0].Title != "Task fix finished" || n.sent[0].Body != "2 of 3 attempts succeeded" || len(n.shown) != 1 {
		t.Fatalf("sent %+v, shown %v", n.sent, n.shown)
	}
	task.Data["task"] = "../x"
	c.handle(task)
	if len(n.sent) != 1 {
		t.Errorf("sent %+v", n.sent)
	}
	if !c.HandleAction("task-fix", notify.ActionDefault) {
		t.Error("the controller did not take its action")
	}
	select {
	case name := <-opened:
		if name != "fix" {
			t.Errorf("opened %q", name)
		}
	case <-time.After(5 * time.Second):
		t.Error("the click opened nothing")
	}
}

// TestIgnore checks the events that show nothing.
func TestIgnore(t *testing.T) {
	n := &fakeNotifier{}
	on := true
	c := New(Options{Notifier: n, Enabled: func() bool { return on }})
	byDaemon := note("box", "finished", "box finished", "")
	byDaemon.Data["shown_by"] = "desktop"
	noSandbox := note("box", "finished", "box finished", "")
	noSandbox.Sandbox = nil
	for _, ev := range []api.Event{
		byDaemon,
		noSandbox,
		note("box", "approval", "box asks for your approval", "Network access to example.com"),
		note("../x", "finished", "x finished", ""),
		note(strings.Repeat("n", 200), "finished", "x finished", ""),
		note("box", "finished", "\x1b\n", ""),
		{Type: "notification"},
		{Type: "notification", Sandbox: ptr("box"), Data: map[string]any{"title": 3, "shown_by": []string{"app"}}},
	} {
		c.handle(ev)
	}
	on = false
	c.handle(note("box", "finished", "box finished", ""))
	if len(n.sent) != 0 {
		t.Errorf("sent %+v", n.sent)
	}
	on = true
	n.err = errors.New("no server")
	c.handle(note("box", "finished", "box finished", ""))
	if len(c.shown) != 0 {
		t.Errorf("shown %v after an error", c.shown)
	}
}

func TestLimit(t *testing.T) {
	n := &fakeNotifier{}
	c := New(Options{Notifier: n})
	for range 10 * notifyRate {
		c.handle(note("box", "finished", "box finished", ""))
	}
	if len(n.sent) != notifyRate {
		t.Errorf("%d notifications, want %d", len(n.sent), notifyRate)
	}
}

func TestHandleAction(t *testing.T) {
	opened := make(chan string, 4)
	c := New(Options{Notifier: &fakeNotifier{}, Open: func(name string) { opened <- name }})
	if c.HandleAction("approval-ap-1", notify.ActionDefault) || c.HandleAction("update-available", notify.ActionDefault) {
		t.Error("the controller took the action of another notification")
	}
	if !c.HandleAction("agent-box", notify.ActionDeny) || !c.HandleAction("agent-box", notify.ActionDefault) {
		t.Error("the controller did not take its action")
	}
	select {
	case name := <-opened:
		if name != "box" {
			t.Errorf("opened %q", name)
		}
	case <-time.After(5 * time.Second):
		t.Error("the click opened nothing")
	}
	if !New(Options{Notifier: &fakeNotifier{}}).HandleAction("agent-box", notify.ActionDefault) {
		t.Error("no Open")
	}
}

// TestRun checks that a slow notification server does not block the
// events.
func TestRun(t *testing.T) {
	n := &fakeNotifier{}
	c := New(Options{Notifier: n})
	for range 3 * queueSize {
		c.HandleEvent(state("box", "working"))
		c.HandleEvent(event("network.decision", "box", nil))
	}
	if len(c.events) != queueSize {
		t.Fatalf("%d events wait", len(c.events))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.HandleEvent(note("box", "failed", "box failed", "API error"))
		if sent, _ := n.count(); sent > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no notification")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if !slices.ContainsFunc(n.sent, func(x notify.Notification) bool { return x.Body == "API error" }) {
		t.Errorf("sent %+v", n.sent)
	}
}

func ptr[T any](v T) *T { return &v }
