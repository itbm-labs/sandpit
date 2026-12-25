package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// shortWait makes the times of sandpit wait short. poll is the time
// between two reads.
func shortWait(t *testing.T, poll time.Duration) {
	t.Helper()
	old := waitTimes
	t.Cleanup(func() { waitTimes = old })
	waitTimes.poll = poll
	waitTimes.noEvents = 10 * time.Millisecond
	waitTimes.idle = 50 * time.Millisecond
	waitTimes.unknown = 50 * time.Millisecond
	waitTimes.lost = 100 * time.Millisecond
}

func agentIs(s api.AgentState) api.AgentStatus { return api.AgentStatus{State: s} }

func agentSays(s api.AgentState, msg string) api.AgentStatus {
	return api.AgentStatus{State: s, Message: &msg}
}

// startWait runs sandpit wait in the background, and returns after the
// command reads the events.
func (h *harness) startWait(args ...string) <-chan int {
	h.t.Helper()
	done := make(chan int, 1)
	go func() { done <- h.run(append([]string{"wait"}, args...)...) }()
	waitUntil(h.t, "wait reads the sandbox after the start of the events", func() bool {
		return len(h.srv.RequestsTo("GET", "/v1/events")) > 0 && len(h.srv.RequestsTo("GET", "/v1/sandboxes/box")) > 1
	})
	return done
}

func waitEnd(t *testing.T, done <-chan int, want int, h *harness) {
	t.Helper()
	select {
	case code := <-done:
		if code != want {
			t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, want, h.out(), h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("sandpit wait did not end; stderr %q", h.errs())
	}
}

// TestWaitFinished follows an agent that asks for a permission, and then
// ends its task.
func TestWaitFinished(t *testing.T) {
	shortWait(t, time.Hour)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.SetAgentState("box", agentIs(api.AgentStateWorking))
	done := h.startWait("box")
	h.srv.SetAgentState("box", agentSays(api.AgentStateWaitingPermission, "Permission to use Bash\x1b[2J"))
	waitUntil(t, "wait tells that the agent waits", func() bool { return strings.Contains(h.errs(), "waits for permission") })
	h.srv.SetAgentState("box", agentIs(api.AgentStateWorking))
	h.srv.SetAgentState("box", agentIs(api.AgentStateFinished))
	waitEnd(t, done, 0, h)
	if h.out() != "finished\n" {
		t.Errorf("stdout %q", h.out())
	}
	e := h.errs()
	if strings.Count(e, "waits for permission") != 1 || !strings.Contains(e, "sandpit attach box") || strings.Contains(e, "\x1b") {
		t.Errorf("stderr %q", e)
	}
}

// TestWaitNow: a state that the agent has already ends the wait.
func TestWaitNow(t *testing.T) {
	shortWait(t, time.Hour)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.SetAgentState("box", agentSays(api.AgentStateFinished, "Done."))
	h.mustRun(0, "wait", "box", "--format", "json")
	var st api.AgentStatus
	if err := json.Unmarshal([]byte(h.out()), &st); err != nil || st.State != api.AgentStateFinished || str(st.Message) != "Done." {
		t.Errorf("json %q: %v", h.out(), err)
	}
	h.srv.SetAgentState("box", agentIs(api.AgentStateWaitingInput))
	h.mustRun(0, "wait", "box", "--for", "finished,input")
	if h.out() != "waiting-input\n" {
		t.Errorf("stdout %q", h.out())
	}
	h.mustRun(0, "wait", "box", "--for", "input", "-q")
	if h.out() != "" || h.errs() != "" {
		t.Errorf("quiet: stdout %q stderr %q", h.out(), h.errs())
	}
}

// TestWaitPendingPermission: a permission request that a hook of the user can
// still allow does not end the wait.
func TestWaitPendingPermission(t *testing.T) {
	shortWait(t, time.Hour)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	pending := api.AgentStatus{State: api.AgentStateWaitingPermission, Source: api.AgentStatusSourceHook, Guess: true}
	h.srv.SetAgentState("box", pending)
	done := h.startWait("box", "--for", "input,finished")
	h.srv.SetAgentState("box", agentIs(api.AgentStateWorking))
	h.srv.SetAgentState("box", pending)
	select {
	case code := <-done:
		t.Fatalf("exit %d; stdout %q", code, h.out())
	case <-time.After(100 * time.Millisecond):
	}
	pending.Guess = false
	h.srv.SetAgentState("box", pending)
	waitEnd(t, done, 0, h)
	if h.out() != "waiting-permission\n" || h.errs() != "" {
		t.Errorf("stdout %q stderr %q", h.out(), h.errs())
	}
}

func TestWaitFailedAgent(t *testing.T) {
	shortWait(t, time.Hour)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.SetAgentState("box", agentIs(api.AgentStateWorking))
	done := h.startWait("box")
	h.srv.SetAgentState("box", agentSays(api.AgentStateFailed, "API error 529"))
	waitEnd(t, done, 1, h)
	if h.out() != "failed\n" || !strings.Contains(h.errs(), "the agent of the sandbox box failed: API error 529") || !strings.Contains(h.errs(), "Hint: ") {
		t.Errorf("stdout %q stderr %q", h.out(), h.errs())
	}
}

// TestWaitInputAgentEnds: an agent program that ended cannot ask, so the
// wait ends. The end of a task does not end the wait.
func TestWaitInputAgentEnds(t *testing.T) {
	shortWait(t, time.Hour)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.SetAgentState("box", agentIs(api.AgentStateFailed))
	done := h.startWait("box", "--for", "input")
	h.srv.SetAgentState("box", agentIs(api.AgentStateFinished))
	h.srv.SetAgentState("box", agentIs(api.AgentStateIdle))
	select {
	case code := <-done:
		t.Fatalf("exit %d after the end of a task; stderr %q", code, h.errs())
	case <-time.After(100 * time.Millisecond):
	}
	h.srv.SetAgentState("box", api.AgentStatus{State: api.AgentStateFinished, Source: api.AgentStatusSourceProcess})
	waitEnd(t, done, 1, h)
	if !strings.Contains(h.errs(), "ended before it waited for you") {
		t.Errorf("stderr %q", h.errs())
	}
}

// TestWaitIdle: an idle agent ends the wait for finished after its work,
// or when it stays idle. An agent that starts is idle only for a moment.
func TestWaitIdle(t *testing.T) {
	shortWait(t, time.Hour)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "codex"})
	h.srv.SetAgentState("box", agentIs(api.AgentStateIdle))
	h.mustRun(0, "wait", "box")
	if h.out() != "idle\n" {
		t.Errorf("stdout %q", h.out())
	}

	waitTimes.idle = time.Hour
	h.srv.SetAgentState("box", agentIs(api.AgentStateStarting))
	reads := len(h.srv.RequestsTo("GET", "/v1/sandboxes/box"))
	done := make(chan int, 1)
	go func() { done <- h.run("wait", "box") }()
	waitUntil(t, "wait reads the state", func() bool { return len(h.srv.RequestsTo("GET", "/v1/sandboxes/box")) > reads+1 })
	h.srv.SetAgentState("box", agentIs(api.AgentStateIdle))
	select {
	case code := <-done:
		t.Fatalf("exit %d for an agent that starts; stderr %q", code, h.errs())
	case <-time.After(100 * time.Millisecond):
	}
	h.srv.SetAgentState("box", agentIs(api.AgentStateWorking))
	h.srv.SetAgentState("box", api.AgentStatus{State: api.AgentStateIdle, Guess: true, Source: api.AgentStatusSourceOutput})
	waitEnd(t, done, 0, h)
}

func TestWaitTimeout(t *testing.T) {
	shortWait(t, 20*time.Millisecond)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.SetAgentState("box", agentIs(api.AgentStateWaitingInput))
	h.mustRun(exitWaitTimeout, "wait", "box", "--timeout", "80ms")
	e := h.errs()
	if h.out() != "" || !strings.Contains(e, "did not get to the state in 80ms; it is now: waits for input") || strings.Count(e, "The agent of box waits for input") != 1 {
		t.Errorf("stdout %q stderr %q", h.out(), e)
	}
}

func TestWaitSignal(t *testing.T) {
	shortWait(t, time.Hour)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.SetAgentState("box", agentIs(api.AgentStateWorking))
	done := h.startWait("box")
	waitUntil(t, "wait gets the signal", func() bool { return h.signal(os.Interrupt) })
	waitEnd(t, done, signalExit(os.Interrupt), h)
}

// TestWaitSandboxStops checks the end of the wait when the sandbox stops
// or goes away, with and without an event.
func TestWaitSandboxStops(t *testing.T) {
	for _, tc := range []struct {
		name  string
		poll  time.Duration
		event bool
		gone  bool
		want  string
	}{
		{"stop event", time.Hour, true, false, "the sandbox box stopped before its agent finished"},
		{"lost event", 10 * time.Millisecond, false, false, "the sandbox box stopped before its agent finished"},
		{"removed", 10 * time.Millisecond, false, true, "the sandbox box was removed before its agent finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortWait(t, tc.poll)
			h := newHarness(t)
			sb := h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
			h.srv.SetAgentState("box", agentIs(api.AgentStateWorking))
			done := h.startWait("box")
			h.srv.Lock()
			if tc.gone {
				delete(h.srv.Sandboxes, sb.Id)
			} else {
				sb.State, sb.AgentStatus = api.SandboxStateStopped, nil
			}
			h.srv.Unlock()
			if tc.event {
				h.srv.Publish("sandbox.state", "box", map[string]any{"sandbox": "box", "state": "stopped"})
			}
			waitEnd(t, done, 1, h)
			if !strings.Contains(h.errs(), tc.want) {
				t.Errorf("stderr %q", h.errs())
			}
		})
	}
}

func TestWaitErrors(t *testing.T) {
	shortWait(t, 10*time.Millisecond)
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "off", Agent: "claude", State: api.SandboxStateStopped})
	h.srv.AddSandbox(api.Sandbox{Name: "fresh", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "old", Agent: "claude", AgentSession: &api.AgentSession{ExecId: "x", Running: true}})
	h.srv.AddSandbox(api.Sandbox{Name: "mcp", Agent: "shell", Helper: &api.SandboxHelper{}})
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"wait"}, 125, "NAME"},
		{[]string{"wait", "nope"}, 125, "not found"},
		{[]string{"wait", "off"}, 1, "does not run (state stopped)\nHint: Start it with: sandpit start off"},
		{[]string{"wait", "fresh"}, 1, "the agent of the sandbox fresh did not start"},
		{[]string{"wait", "old"}, 125, "the daemon does not know what the agent of the sandbox old does"},
		{[]string{"wait", "mcp"}, 125, "has no agent"},
		{[]string{"wait", "off", "--for", "coffee"}, 125, `invalid argument "coffee" for --for`},
		{[]string{"wait", "off", "--for", ""}, 125, "--for needs a value"},
		{[]string{"wait", "off", "--timeout", "-1s"}, 125, "--timeout must not be negative"},
	} {
		if code := h.run(tc.args...); code != tc.code || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("sandpit %v: exit %d stderr %q; want %d %q", tc.args, code, h.errs(), tc.code, tc.want)
		}
	}
}

// TestActivityOutput checks the state of the agent in ls and in inspect.
func TestActivityOutput(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "b", Agent: "codex"})
	h.srv.AddSandbox(api.Sandbox{Name: "c", Agent: "shell"})
	msg := "Permission to use Bash\x1b]0;x\a"
	h.srv.SetAgentState("a", api.AgentStatus{State: api.AgentStateWaitingPermission, Message: &msg, Since: time.Now().Add(-3*time.Minute - time.Second)})
	h.srv.SetAgentState("b", api.AgentStatus{State: api.AgentStateIdle, Guess: true, Source: api.AgentStatusSourceOutput, Since: time.Now().Add(-2*time.Hour - time.Second)})
	h.mustRun(0, "ls")
	lines := strings.Split(h.out(), "\n")
	if !strings.Contains(lines[0], "ACTIVITY") || !strings.Contains(lines[1], "waits for permission (3m)") || !strings.Contains(lines[2], "idle? (2h)") {
		t.Errorf("ls = %q", h.out())
	}
	if f := strings.Fields(lines[3]); f[3] != "-" {
		t.Errorf("ls with no state = %q", lines[3])
	}
	h.mustRun(0, "inspect", "a")
	if o := h.out(); !strings.Contains(o, "Activity:") || !strings.Contains(o, "waits for permission (3m)") || !strings.Contains(o, "Permission to use Bash") || strings.Contains(o, "\x1b") {
		t.Errorf("inspect a = %q", o)
	}
	h.mustRun(0, "inspect", "b")
	if o := h.out(); !strings.Contains(o, "idle? (2h), a guess from the terminal output") || strings.Contains(o, "Agent message") {
		t.Errorf("inspect b = %q", o)
	}
	h.mustRun(0, "inspect", "c")
	if strings.Contains(h.out(), "Activity:") {
		t.Errorf("inspect c = %q", h.out())
	}
}

// TestDoctorNotifications checks the line of doctor about the
// notifications.
func TestDoctorNotifications(t *testing.T) {
	reason := "Cannot connect to the D-Bus session bus.\x1b[2J"
	events := []string{"finished"}
	for _, tc := range []struct {
		info   api.NotificationInfo
		status string
		want   string
	}{
		{api.NotificationInfo{ShownBy: api.NotificationInfoShownByApp, Events: events}, checkOK, "the desktop app shows them"},
		{api.NotificationInfo{ShownBy: api.NotificationInfoShownByDesktop, Events: events}, checkOK, "on this desktop"},
		{api.NotificationInfo{ShownBy: api.NotificationInfoShownByNone, Events: events, Reason: &reason}, checkInfo, "only an attached terminal"},
		{api.NotificationInfo{ShownBy: api.NotificationInfoShownByDesktop}, checkInfo, "off"},
	} {
		c := checkNotifications(&tc.info)
		if c.Status != tc.status || !strings.Contains(c.Message, tc.want) || (c.Status == checkInfo) != (c.Hint != "") {
			t.Errorf("%+v: %+v", tc.info, c)
		}
	}
	h := newHarness(t)
	h.run("doctor")
	if strings.Contains(h.out(), "notifications") {
		t.Errorf("doctor with an old daemon: %s", h.out())
	}
	h.srv.Lock()
	h.srv.Info.Notifications = &api.NotificationInfo{ShownBy: api.NotificationInfoShownByNone, Events: events, Reason: &reason}
	h.srv.Unlock()
	h.run("doctor")
	if o := h.out(); !strings.Contains(o, "only an attached terminal shows them") || !strings.Contains(o, "Cannot connect to the D-Bus session bus.") || strings.Contains(o, "\x1b") {
		t.Errorf("doctor: %q", o)
	}
}
