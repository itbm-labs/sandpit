package notifier

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/hostnotify"
)

// world is a daemon with sandboxes and a desktop.
type world struct {
	t   *testing.T
	bus *events.Bus
	n   *Notifier

	mu     sync.Mutex
	status map[string]agentstate.Status
	inUse  map[string]bool
	hooks  []string
	set    config.Notifications
	// desktop has the notifications that show, by ID. log has each call.
	desktop map[string]string
	log     []string
	err     error
}

func (w *world) AgentStatus(name string) (agentstate.Status, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	st, ok := w.status[name]
	return st, ok
}

func (w *world) AgentInUse(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.inUse[name]
}

func (w *world) NotifyHooks(name, event, title, message string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hooks = append(w.hooks, name+"|"+event+"|"+title+"|"+message)
}

func (w *world) NotifyTaskHooks(task, repository, event, title, message string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hooks = append(w.hooks, "task "+task+"|"+repository+"|"+event+"|"+title+"|"+message)
}

func (w *world) Show(_ context.Context, m hostnotify.Notification) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		w.log = append(w.log, "error")
		return w.err
	}
	w.desktop[m.ID] = m.Title
	w.log = append(w.log, m.Title+": "+m.Body)
	return nil
}

func (w *world) Remove(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.desktop, id)
	return nil
}

func (w *world) Check(context.Context) error { return w.err }
func (w *world) Close() error                { return nil }

// newWorld returns a daemon with a Notifier that does not run yet.
func newWorld(t *testing.T, file string) *world {
	w := &world{t: t, bus: events.NewBus(0), status: map[string]agentstate.Status{}, inUse: map[string]bool{}, desktop: map[string]string{}}
	w.n = New(Options{Bus: w.bus, Sandboxes: w, Desktop: w, File: file, Settings: func() config.Notifications {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.set
	}})
	return w
}

// run runs a test with a Notifier on a fake clock.
func run(t *testing.T, fn func(w *world)) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t, "")
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); w.n.Run(ctx) }()
		synctest.Wait()
		fn(w)
		cancel()
		<-done
	})
}

// state changes the state of the agent of a sandbox.
func (w *world) state(name string, seq uint64, s agentstate.State, msg string) {
	w.stateSince(name, seq, s, msg, time.Now())
}

func (w *world) stateSince(name string, seq uint64, s agentstate.State, msg string, since time.Time) {
	w.mu.Lock()
	w.status[name] = agentstate.Status{State: s, Source: agentstate.SourceHook, Message: msg, Since: since, Seq: seq}
	w.mu.Unlock()
	w.bus.Publish(events.Event{Type: events.TypeAgentState, Sandbox: name, Data: events.AgentStateEvent{Sandbox: name, Agent: "claude", State: string(s)}})
	synctest.Wait()
}

func (w *world) stop(name string) {
	w.mu.Lock()
	delete(w.status, name)
	w.mu.Unlock()
	w.bus.Publish(events.Event{Type: events.TypeSandboxState, Sandbox: name, Data: map[string]string{"state": "stopped"}})
	synctest.Wait()
}

func (w *world) use(name string, on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inUse[name] = on
}

func (w *world) wait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// want checks the calls to the desktop since the last check, and the
// notifications that show now.
func (w *world) want(calls []string, showing ...string) {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Equal(w.log, calls) {
		w.t.Errorf("desktop calls:\n got %q\nwant %q", w.log, calls)
	}
	w.log = nil
	var got []string
	for id := range w.desktop {
		got = append(got, id)
	}
	slices.Sort(got)
	if !slices.Equal(got, showing) {
		w.t.Errorf("the desktop shows %q, want %q", got, showing)
	}
}

func TestOneNotificationForEachWait(t *testing.T) {
	run(t, func(w *world) {
		sub := w.bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeNotification}}, 10)
		defer sub.Close()
		w.state("box", 1, agentstate.Starting, "")
		w.state("box", 2, agentstate.Working, "")
		w.wait(10 * time.Second)
		w.want(nil)
		w.state("box", 3, agentstate.WaitingPermission, "Permission to use Bash")
		w.want(nil) // not at once
		w.wait(2 * time.Second)
		w.want([]string{"box waits for your permission: Permission to use Bash"}, "agent.box")
		e := <-sub.C
		if d := e.Data.(events.NotificationEvent); d != (events.NotificationEvent{Sandbox: "box", Agent: "claude", Event: "waiting-permission",
			Title: "box waits for your permission", Message: "Permission to use Bash", ShownBy: events.ShownByDesktop}) {
			t.Errorf("event %+v", d)
		}
		// The same occurrence again, for example with another message.
		w.stateSince("box", 3, agentstate.WaitingPermission, "x", time.Now().Add(-2*time.Second))
		w.wait(time.Minute)
		w.want(nil, "agent.box")

		// A guess that was wrong: the wait comes back with its number.
		since := time.Now()
		w.state("box", 5, agentstate.WaitingInput, "A or B?")
		w.wait(2 * time.Second)
		w.want([]string{"box waits for your answer: A or B?"}, "agent.box")
		w.state("box", 6, agentstate.Working, "")
		w.want(nil)
		w.wait(2 * time.Second)
		w.stateSince("box", 5, agentstate.WaitingInput, "A or B?", since)
		w.wait(time.Minute)
		w.want(nil)

		w.state("box", 7, agentstate.Working, "")
		w.state("box", 8, agentstate.Finished, "")
		w.wait(2 * time.Second)
		w.want([]string{"box finished: Agent: claude"}, "agent.box")
		// The agent becomes idle by itself: the user did not see the end.
		w.state("box", 9, agentstate.Idle, "")
		w.want(nil, "agent.box")
		w.state("box", 10, agentstate.Working, "")
		w.want(nil)
		if len(w.hooks) != 3 || w.hooks[0] != "box|waiting-permission|box waits for your permission|Permission to use Bash" {
			t.Errorf("hooks %q", w.hooks)
		}
	})
}

// The agent tells some seconds later that it waits for a permission: this is
// the same wait.
func TestWaitGetsItsType(t *testing.T) {
	run(t, func(w *world) {
		since := time.Now()
		w.state("box", 1, agentstate.WaitingInput, "Needs your choice")
		w.wait(6 * time.Second)
		w.want([]string{"box waits for your answer: Needs your choice"}, "agent.box")
		w.stateSince("box", 1, agentstate.WaitingPermission, "Needs your choice", since)
		w.wait(time.Minute)
		w.want(nil, "agent.box")
		w.state("box", 2, agentstate.Working, "")
		w.want(nil)
	})
}

// TestPendingPermission: while a hook of the user can still allow the tool
// call, the agent does not need the user.
func TestPendingPermission(t *testing.T) {
	run(t, func(w *world) {
		pending := func(seq uint64, guess bool, since time.Time) {
			w.mu.Lock()
			w.status["box"] = agentstate.Status{State: agentstate.WaitingPermission, Source: agentstate.SourceHook, Guess: guess, Since: since, Seq: seq}
			w.mu.Unlock()
			w.bus.Publish(events.Event{Type: events.TypeAgentState, Sandbox: "box", Data: events.AgentStateEvent{Sandbox: "box", Agent: "claude", State: "waiting-permission", Guess: guess}})
			synctest.Wait()
		}
		w.state("box", 1, agentstate.Working, "")
		pending(2, true, time.Now())
		w.wait(5 * time.Second)
		w.state("box", 3, agentstate.Working, "")
		w.wait(5 * time.Second)
		w.want(nil)

		since := time.Now()
		pending(4, true, since)
		w.wait(2 * time.Second)
		w.want(nil)
		pending(4, false, since)
		w.wait(2 * time.Second)
		w.want([]string{"box waits for your permission: Agent: claude"}, "agent.box")
	})
}

// An agent that goes on by itself disturbs nobody.
func TestShortWait(t *testing.T) {
	run(t, func(w *world) {
		for i := range uint64(20) {
			w.state("box", 2*i+1, agentstate.WaitingPermission, "")
			w.wait(200 * time.Millisecond)
			w.state("box", 2*i+2, agentstate.Working, "")
			w.wait(200 * time.Millisecond)
		}
		w.wait(time.Minute)
		w.want(nil)
	})
}

func TestUserAtTheTerminal(t *testing.T) {
	run(t, func(w *world) {
		w.use("box", true)
		w.state("box", 1, agentstate.Finished, "Done.")
		w.wait(time.Minute)
		w.use("box", false)
		w.wait(time.Minute)
		w.want(nil) // the user saw the end

		w.use("box", true)
		w.state("box", 2, agentstate.WaitingPermission, "")
		w.wait(time.Minute)
		w.want(nil)
		w.use("box", false) // the user goes away with no answer
		w.wait(3 * time.Second)
		w.want([]string{"box waits for your permission: Agent: claude"}, "agent.box")
	})
}

func TestStopAndStartAgain(t *testing.T) {
	run(t, func(w *world) {
		w.state("box", 7, agentstate.WaitingInput, "")
		w.wait(2 * time.Second)
		w.want([]string{"box waits for your answer: Agent: claude"}, "agent.box")
		w.stop("box")
		w.want(nil)
		// The numbers start again.
		w.wait(10 * time.Second)
		w.state("box", 2, agentstate.WaitingInput, "")
		w.wait(2 * time.Second)
		w.want([]string{"box waits for your answer: Agent: claude"}, "agent.box")
		if len(w.n.boxes) != 1 {
			t.Errorf("%d boxes", len(w.n.boxes))
		}
		w.stop("box")
		if len(w.n.boxes) != 0 {
			t.Errorf("%d boxes after the stop", len(w.n.boxes))
		}
	})
}

// After a start of the daemon, an old state makes no notification.
func TestOldState(t *testing.T) {
	run(t, func(w *world) {
		w.stateSince("old", 4, agentstate.WaitingInput, "", time.Now().Add(-time.Hour))
		w.stateSince("new", 4, agentstate.WaitingInput, "", time.Now().Add(-10*time.Second))
		w.wait(5 * time.Second)
		w.want([]string{"new waits for your answer: Agent: claude"}, "agent.new")
	})
}

// A restart of the daemon does not repeat a notification. A state that
// started while no daemon ran gives one.
func TestRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "notifications.json")
	synctest.Test(t, func(t *testing.T) {
		status := map[string]agentstate.Status{}
		daemon := func(fn func(w *world)) {
			w := newWorld(t, file)
			maps.Copy(w.status, status)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); w.n.Run(ctx) }()
			synctest.Wait()
			fn(w)
			cancel()
			<-done
			maps.Copy(status, w.status)
		}
		// again gives the states as a new daemon gets them: the time has a
		// small error.
		again := func(w *world, name string) {
			st := status[name]
			w.stateSince(name, st.Seq, st.State, st.Message, st.Since.Add(20*time.Millisecond))
		}
		daemon(func(w *world) {
			w.state("told", 4, agentstate.WaitingInput, "secret")
			w.state("used", 5, agentstate.Finished, "")
			w.use("used", true)
			w.wait(2 * time.Second)
			w.want([]string{"told waits for your answer: secret"}, "agent.told")
			w.state("down", 7, agentstate.Working, "")
		})
		time.Sleep(10 * time.Second)
		status["down"] = agentstate.Status{State: agentstate.Finished, Source: agentstate.SourceHook, Since: time.Now(), Seq: 8}
		time.Sleep(10 * time.Second)
		daemon(func(w *world) {
			for _, name := range []string{"told", "used", "down"} {
				again(w, name)
			}
			w.wait(5 * time.Second)
			w.want([]string{"down finished: Agent: claude"}, "agent.down")
			w.state("told", 5, agentstate.Working, "")
			w.state("told", 6, agentstate.WaitingInput, "")
			w.wait(2 * time.Second)
			w.want([]string{"told waits for your answer: Agent: claude"}, "agent.down", "agent.told")
		})
		b, err := os.ReadFile(file)
		if err != nil || strings.Contains(string(b), "secret") {
			t.Errorf("the file has %q, %v", b, err)
		}
		// The file has only the states of the last minute.
		time.Sleep(time.Hour)
		daemon(func(w *world) {
			w.state("last", 1, agentstate.Finished, "")
			w.wait(2 * time.Second)
		})
		if known, err := readKnown(file); err != nil || len(known) != 1 || known["last"].Seq != 1 {
			t.Errorf("the file has %+v, %v", known, err)
		}
	})
}

// A file that is not good stops no notification.
func TestDamagedFile(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"agents":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{bad, filepath.Join(dir, "none", "x.json")} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t, file)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); w.n.Run(ctx) }()
			synctest.Wait()
			w.state("box", 1, agentstate.Finished, "")
			w.wait(2 * time.Second)
			w.want([]string{"box finished: Agent: claude"}, "agent.box")
			cancel()
			<-done
		})
	}
	if known, err := readKnown(bad); err != nil || len(known) != 1 {
		t.Errorf("the damaged file has %+v, %v after a notification", known, err)
	}
}

func TestSettings(t *testing.T) {
	run(t, func(w *world) {
		sub := w.bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeNotification}}, 100)
		defer sub.Close()
		seq := uint64(0)
		next := func(s agentstate.State) *events.NotificationEvent {
			seq++
			w.state("box", seq, agentstate.Working, "")
			seq++
			w.state("box", seq, s, "")
			w.wait(30 * time.Second)
			select {
			case e := <-sub.C:
				d := e.Data.(events.NotificationEvent)
				return &d
			default:
				return nil
			}
		}
		if ev := next(agentstate.Idle); ev != nil {
			t.Errorf("idle is on: %+v", ev)
		}
		w.set.Events = []string{config.NotifyIdle}
		if ev := next(agentstate.Idle); ev == nil || ev.Title != "box is idle" {
			t.Errorf("idle: %+v", ev)
		}
		if ev := next(agentstate.Finished); ev != nil {
			t.Errorf("finished is off: %+v", ev)
		}
		w.set.Events = []string{}
		if ev := next(agentstate.WaitingInput); ev != nil {
			t.Errorf("an empty list: %+v", ev)
		}
		w.set = config.Notifications{Desktop: config.NotifyOff}
		if ev := next(agentstate.Failed); ev == nil || ev.ShownBy != events.ShownByNone || !ev.Terminal {
			t.Errorf("desktop off: %+v", ev)
		}
		if by, reason := w.n.Info(t.Context()); by != events.ShownByNone || !strings.Contains(reason, "notifications.desktop") {
			t.Errorf("info: %q, %q", by, reason)
		}
		w.set.Terminal = config.NotifyOff
		if ev := next(agentstate.Failed); ev == nil || ev.Terminal {
			t.Errorf("terminal off: %+v", ev)
		}
		w.set = config.Notifications{Terminal: config.NotifyOn}
		if ev := next(agentstate.Failed); ev == nil || ev.ShownBy != events.ShownByDesktop || !ev.Terminal {
			t.Errorf("terminal on: %+v", ev)
		}
	})
}

func TestAppShows(t *testing.T) {
	run(t, func(w *world) {
		sub := w.bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeNotification}}, 100)
		defer sub.Close()
		release := w.n.AddApp()
		w.state("box", 1, agentstate.Finished, "")
		w.wait(2 * time.Second)
		w.want(nil)
		if d := (<-sub.C).Data.(events.NotificationEvent); d.ShownBy != events.ShownByApp || d.Terminal {
			t.Errorf("event %+v", d)
		}
		if by, _ := w.n.Info(t.Context()); by != events.ShownByApp {
			t.Errorf("info %q", by)
		}
		release()
		release()
		w.state("box", 2, agentstate.WaitingInput, "")
		w.wait(2 * time.Second)
		w.want([]string{"box waits for your answer: Agent: claude"}, "agent.box")
	})
}

// With no desktop, an attached terminal shows the notification, and the
// daemon does not ask the desktop each time.
func TestNoDesktop(t *testing.T) {
	run(t, func(w *world) {
		w.err = errors.New("the bus is away")
		sub := w.bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeNotification}}, 100)
		defer sub.Close()
		for i := range uint64(3) {
			w.state("box", i+1, agentstate.States()[2+i], "")
			w.wait(2 * time.Second)
			if d := (<-sub.C).Data.(events.NotificationEvent); d.ShownBy != events.ShownByNone || !d.Terminal {
				t.Errorf("event %+v", d)
			}
		}
		w.want([]string{"error"})
		if by, reason := w.n.Info(t.Context()); by != events.ShownByNone || reason != "The bus is away." {
			t.Errorf("info: %q, %q", by, reason)
		}
		w.err = nil
		w.wait(time.Minute)
		w.state("box", 9, agentstate.WaitingInput, "")
		w.wait(2 * time.Second)
		w.want([]string{"box waits for your answer: Agent: claude"}, "agent.box")
	})
}

// The end of a task goes to the desktop and to the hooks, but not to a
// terminal. It uses the settings of the events finished and failed.
func TestTaskEnded(t *testing.T) {
	run(t, func(w *world) {
		sub := w.bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeNotification}}, 100)
		defer sub.Close()
		good := Task{Name: "fix", Repository: "/r", Attempts: 3, Succeeded: 2}
		w.n.TaskEnded(good)
		w.wait(0)
		w.want([]string{"Task fix finished: 2 of 3 attempts succeeded"}, "task.fix")
		if d := (<-sub.C).Data.(events.NotificationEvent); d.Task != "fix" || d.Sandbox != "" || d.Event != "finished" || d.ShownBy != events.ShownByDesktop || d.Terminal {
			t.Errorf("event %+v", d)
		}
		w.n.TaskEnded(Task{Name: "fix", Repository: "/r", Attempts: 1, Check: true})
		w.wait(0)
		w.want([]string{"Task fix failed: 0 of 1 attempt succeeded"}, "task.fix")
		<-sub.C
		w.n.TaskEnded(Task{Name: "two", Repository: "/r", Attempts: 2, Succeeded: 2, Check: true, Passed: 1})
		w.wait(0)
		w.want([]string{"Task two finished: 2 of 2 attempts succeeded, and 1 passed the check"}, "task.fix", "task.two")
		<-sub.C
		// No desktop: the terminals of the agents do not show it.
		w.mu.Lock()
		w.set = config.Notifications{Desktop: config.NotifyOff, Terminal: config.NotifyOn}
		w.hooks = nil
		w.mu.Unlock()
		w.n.TaskEnded(good)
		w.wait(0)
		if d := (<-sub.C).Data.(events.NotificationEvent); d.ShownBy != events.ShownByNone || d.Terminal {
			t.Errorf("event %+v", d)
		}
		if want := []string{"task fix|/r|finished|Task fix finished|2 of 3 attempts succeeded"}; !slices.Equal(w.hooks, want) {
			t.Errorf("hooks %q, want %q", w.hooks, want)
		}
		// The user does not want the event.
		w.mu.Lock()
		w.set, w.hooks = config.Notifications{Events: []string{config.NotifyFailed}}, nil
		w.mu.Unlock()
		w.n.TaskEnded(good)
		w.wait(time.Second)
		w.want(nil, "task.fix", "task.two")
		if len(w.hooks) != 0 || len(sub.C) != 0 {
			t.Errorf("hooks %q, %d events", w.hooks, len(sub.C))
		}
	})
}

func TestLimits(t *testing.T) {
	run(t, func(w *world) {
		seq := uint64(0)
		burst := func(name string, count int) {
			for range count {
				seq++
				w.state(name, seq, agentstate.WaitingInput, "")
				w.wait(1100 * time.Millisecond)
				seq++
				w.state(name, seq, agentstate.Working, "")
			}
		}
		burst("loop", 20)
		if len(w.log) != maxPerSandbox {
			t.Errorf("%d notifications of one sandbox", len(w.log))
		}
		// Another sandbox still gets its notification.
		burst("other", 1)
		if len(w.log) != maxPerSandbox+1 {
			t.Errorf("%d notifications", len(w.log))
		}
		w.wait(2 * time.Minute)
		w.log = nil
		for i := range 40 {
			w.state(fmt.Sprintf("box%d", i), 1, agentstate.WaitingInput, "")
		}
		w.wait(2 * time.Second)
		if len(w.log) != maxTotal {
			t.Errorf("%d notifications of all sandboxes", len(w.log))
		}
	})
}

func TestApprovals(t *testing.T) {
	run(t, func(w *world) {
		send := func(typ string, p approvals.Pending) {
			w.bus.Publish(events.Event{Type: typ, Sandbox: p.Sandbox, Data: p})
			synctest.Wait()
		}
		one := approvals.Pending{ID: "1", Kind: approvals.KindNetwork, Sandbox: "box", Host: "example.com\n\u202eevil"}
		send(events.TypeApprovalRequested, one)
		w.wait(2 * time.Second)
		w.want([]string{"box asks for your approval: Network access to example.com"}, "approval.box")
		two := approvals.Pending{ID: "2", Kind: approvals.KindSSHSign, Sandbox: "box"}
		send(events.TypeApprovalRequested, two)
		w.wait(2 * time.Second)
		w.want([]string{"box asks for 2 approvals: "}, "approval.box")
		send(events.TypeApprovalResolved, one)
		w.want(nil, "approval.box")
		send(events.TypeApprovalResolved, two)
		w.want(nil)
		// An answer in the delay.
		send(events.TypeApprovalRequested, one)
		send(events.TypeApprovalResolved, one)
		w.wait(time.Minute)
		w.want(nil)
		if len(w.n.boxes) != 0 {
			t.Errorf("%d boxes", len(w.n.boxes))
		}
	})
}

// The notifications of a wait go away with the daemon.
func TestEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{t: t, bus: events.NewBus(0), status: map[string]agentstate.Status{}, desktop: map[string]string{}}
		w.n = New(Options{Bus: w.bus, Sandboxes: w, Desktop: w, Settings: func() config.Notifications { return config.Notifications{} }})
		// The events before Run count too.
		w.state("wait", 1, agentstate.WaitingInput, "")
		w.state("end", 1, agentstate.Finished, "")
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); w.n.Run(ctx) }()
		w.wait(2 * time.Second)
		cancel()
		<-done
		if len(w.log) != 2 || len(w.desktop) != 1 || w.desktop["agent.end"] == "" {
			t.Errorf("log %q, desktop %q", w.log, w.desktop)
		}
	})
}
