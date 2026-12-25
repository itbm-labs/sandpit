package cli

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/waittest"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

func noteEnv(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

// newTestNotes returns an agentNotes with no event stream, for a terminal
// that knows OSC 9.
func newTestNotes(t *testing.T, hold time.Duration) (*agentNotes, *lockedBuffer) {
	t.Helper()
	old := noteHold
	t.Cleanup(func() { noteHold = old })
	noteHold = hold
	out := &lockedBuffer{}
	n := &agentNotes{out: out, getenv: noteEnv("TERM", "xterm-256color", "TERM_PROGRAM", "ghostty"), name: "box", cancel: func() {}}
	return n, out
}

func (n *agentNotes) say(t *testing.T, s string) {
	t.Helper()
	if c, err := io.WriteString(n, s); err != nil || c != len(s) {
		t.Fatalf("write %q: %d, %v", s, c, err)
	}
}

func notification(event, title, message, shownBy string, terminal bool) api.Event {
	return api.Event{Type: "notification", Data: map[string]any{
		"event": event, "title": title, "message": message, "shown_by": shownBy, "terminal": terminal,
	}}
}

func stateEvent(s api.AgentState) api.Event {
	return api.Event{Type: "agent.state", Data: map[string]any{"state": string(s)}}
}

// TestAgentNotePasses: a notification of the agent that the daemon did not
// tell goes to the terminal, with the name of the sandbox.
func TestAgentNotePasses(t *testing.T) { synctest.Test(t, testAgentNotePasses) }

func testAgentNotePasses(t *testing.T) {
	n, out := newTestNotes(t, 20*time.Millisecond)
	n.say(t, "abc\x1b]777;notify;Build;all done\x1b\\def\a")
	if got := out.String(); got != "abcdef\a" {
		t.Fatalf("output %q", got)
	}
	waitUntil(t, "the notification of the agent", func() bool { return strings.HasSuffix(out.String(), "\x1b]9;box: Build: all done\x1b\\") })
}

// TestAgentNoteOnce: the user gets one notification when the daemon tells
// the same state, before or after the agent.
func TestAgentNoteOnce(t *testing.T) { synctest.Test(t, testAgentNoteOnce) }

func testAgentNoteOnce(t *testing.T) {
	n, out := newTestNotes(t, 30*time.Millisecond)
	n.say(t, "\x1b]9;Claude needs your permission\a")
	n.event(notification("waiting-permission", "box waits for your permission", "Permission to use Bash", "desktop", false))
	n.say(t, "\x1b]9;Claude needs your permission again\a")
	time.Sleep(60 * time.Millisecond)
	if out.String() != "" {
		t.Errorf("the desktop told it, and the terminal got %q", out.String())
	}
	// The agent tells the type of the same wait later.
	later := stateEvent(api.AgentStateWaitingPermission)
	later.Data["previous"] = "waiting-input"
	n.event(later)
	n.say(t, "\x1b]9;Claude needs your permission\a")
	time.Sleep(60 * time.Millisecond)
	if out.String() != "" {
		t.Errorf("the terminal got a second notification %q", out.String())
	}

	// The agent goes on, and asks again. Now only the terminal tells it.
	n.event(stateEvent(api.AgentStateWorking))
	n.say(t, "\x1b]9;Claude needs your permission\a")
	n.event(stateEvent(api.AgentStateWaitingPermission))
	n.event(notification("waiting-permission", "box waits for your permission", "Permission to use Edit", "none", true))
	n.event(stateEvent(api.AgentStateIdle))
	n.say(t, "\x1b]9;Claude needs your attention\a")
	time.Sleep(60 * time.Millisecond)
	if want := "\x1b]9;box waits for your permission: Permission to use Edit\x1b\\"; out.String() != want {
		t.Errorf("terminal got %q, want %q", out.String(), want)
	}
}

// TestAgentNoteNobodyTold: when the settings turn all the notifications
// off, or for an approval, the notification of the agent passes.
func TestAgentNoteNobodyTold(t *testing.T) { synctest.Test(t, testAgentNoteNobodyTold) }

func testAgentNoteNobodyTold(t *testing.T) {
	n, out := newTestNotes(t, 20*time.Millisecond)
	n.say(t, "\x1b]9;ready\a")
	n.event(notification("finished", "box finished", "", "none", false))
	n.event(notification("approval", "box asks for your approval", "", "desktop", false))
	waitUntil(t, "the notification of the agent", func() bool { return out.String() == "\x1b]9;box: ready\x1b\\" })
}

// TestAgentNoteWaitsForDaemon: the daemon tells a wait only when the user is
// not at the terminal any more. The notification of the agent for the same
// wait must not come before it.
func TestAgentNoteWaitsForDaemon(t *testing.T) { synctest.Test(t, testAgentNoteWaitsForDaemon) }

func testAgentNoteWaitsForDaemon(t *testing.T) {
	const ask = "\x1b]9;Claude needs your permission\a"
	start := func() (*agentNotes, *lockedBuffer) {
		n, out := newTestNotes(t, 20*time.Millisecond)
		n.tells = []string{"waiting-permission", "finished"}
		n.event(stateEvent(api.AgentStateWorking))
		return n, out
	}
	n, out := start()
	n.say(t, ask)
	n.event(stateEvent(api.AgentStateWaitingPermission))
	time.Sleep(80 * time.Millisecond)
	n.say(t, ask)
	time.Sleep(80 * time.Millisecond)
	if out.String() != "" {
		t.Fatalf("the terminal got %q before the daemon told the user", out.String())
	}
	n.event(notification("waiting-permission", "box waits for your permission", "", "none", true))
	n.say(t, ask)
	time.Sleep(80 * time.Millisecond)
	const told = "\x1b]9;box waits for your permission\x1b\\"
	if out.String() != told {
		t.Fatalf("the terminal got %q, want %q", out.String(), told)
	}

	// The user answered, so the notification is of no use.
	n, out = start()
	n.event(stateEvent(api.AgentStateWaitingPermission))
	n.say(t, ask)
	time.Sleep(80 * time.Millisecond)
	n.event(stateEvent(api.AgentStateWorking))
	time.Sleep(80 * time.Millisecond)
	n.stop(true)
	if out.String() != "" {
		t.Errorf("the terminal got %q after the answer", out.String())
	}

	// No program showed the notification of the daemon.
	n, out = start()
	n.event(stateEvent(api.AgentStateWaitingPermission))
	n.say(t, ask)
	time.Sleep(80 * time.Millisecond)
	n.event(notification("waiting-permission", "box waits for your permission", "", "none", false))
	if want := "\x1b]9;box: Claude needs your permission\x1b\\"; out.String() != want {
		t.Errorf("the terminal got %q, want %q", out.String(), want)
	}

	// The daemon does not tell the end of a task to a user who is at the
	// terminal. Then the agent can tell it.
	n, out = start()
	n.say(t, "\x1b]9;ready\a")
	n.event(stateEvent(api.AgentStateFinished))
	waitUntil(t, "the notification of the agent", func() bool { return out.String() == "\x1b]9;box: ready\x1b\\" })
}

// TestAgentNoteReplay: the first output of an attach has old sequences.
func TestAgentNoteReplay(t *testing.T) { synctest.Test(t, testAgentNoteReplay) }

func testAgentNoteReplay(t *testing.T) {
	old := noteReplay
	t.Cleanup(func() { noteReplay = old })
	noteReplay = 100 * time.Millisecond
	n, out := newTestNotes(t, time.Millisecond)
	n.replay = true
	time.Sleep(110 * time.Millisecond) // the attach needs some time
	n.say(t, "old\x1b]9;old\a")
	n.say(t, "\x1b]9;old too\a")
	time.Sleep(150 * time.Millisecond)
	if out.String() != "old" {
		t.Fatalf("output %q", out.String())
	}
	n.say(t, "\x1b]9;new\a")
	waitUntil(t, "the new notification", func() bool { return out.String() == "old\x1b]9;box: new\x1b\\" })
}

// TestAgentNoteRestart: a new connection sends old sequences again, also
// after a connection that cut a sequence.
func TestAgentNoteRestart(t *testing.T) { synctest.Test(t, testAgentNoteRestart) }

func testAgentNoteRestart(t *testing.T) {
	old := noteReplay
	t.Cleanup(func() { noteReplay = old })
	noteReplay = 100 * time.Millisecond
	n, out := newTestNotes(t, time.Millisecond)
	n.say(t, "a\x1b]9;cut")
	n.restart()
	n.say(t, "b\x1b]9;old\a")
	time.Sleep(150 * time.Millisecond)
	if out.String() != "ab" {
		t.Fatalf("output %q", out.String())
	}
	n.say(t, "\x1b]9;new\a")
	waitUntil(t, "the new notification", func() bool { return out.String() == "ab\x1b]9;box: new\x1b\\" })
}

// TestAgentNoteSafePlace: a notification does not break a sequence or a
// character of the agent.
func TestAgentNoteSafePlace(t *testing.T) {
	n, out := newTestNotes(t, time.Hour)
	n.say(t, "\x1b]7501;state=done:msg=RG9uZQ==\a") // for the terminal of the user
	n.say(t, "x\xe2\x82")
	n.event(notification("finished", "box finished", "", "none", true))
	n.say(t, "\xac\x1b[3")
	n.say(t, "1mred")
	want := "\x1b]7501;state=done:msg=RG9uZQ==\ax\u20ac\x1b[31mred\x1b]9;box finished\x1b\\"
	if out.String() != want {
		t.Errorf("output %q, want %q", out.String(), want)
	}
}

func TestAgentNoteLimit(t *testing.T) {
	n, out := newTestNotes(t, time.Hour)
	n.noEvents = true
	for range 100 {
		n.say(t, "\x1b]9;x\a")
	}
	if c := strings.Count(out.String(), "\x1b]9;"); c != maxAgentNotes {
		t.Errorf("%d notifications, want %d", c, maxAgentNotes)
	}
}

func TestAgentNoteStop(t *testing.T) {
	n, out := newTestNotes(t, time.Hour)
	n.say(t, "\x1b]9;done\a")
	n.stop(true)
	n.event(notification("finished", "box finished", "", "none", true))
	n.say(t, "end\x1b]9;more\a")
	if want := "\x1b]9;box: done\x1b\\end"; out.String() != want {
		t.Errorf("output %q, want %q", out.String(), want)
	}
	n, out = newTestNotes(t, time.Hour)
	n.say(t, "\x1b]9;done\a")
	n.stop(false)
	if out.String() != "" {
		t.Errorf("output after a signal %q", out.String())
	}
}

func TestNoteSequence(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  func(string) string
		want string
	}{
		{"iterm", noteEnv("TERM", "xterm-256color", "TERM_PROGRAM", "iTerm.app"), "\x1b]9;a;b: c\x1b\\"},
		{"unknown", noteEnv("TERM", "xterm-256color", "TERM_PROGRAM", "Apple_Terminal"), "\x1b]9;a;b: c\x1b\\\a"},
		{"kitty", noteEnv("TERM", "xterm-kitty"), "\x1b]99;i=sandpit:d=0:o=unfocused:e=1;YTti\x1b\\\x1b]99;i=sandpit:d=1:p=body:e=1;Yw==\x1b\\"},
		{"foot", noteEnv("TERM", "foot"), "\x1b]777;notify;a,b;c\x1b\\"},
		{"vte", noteEnv("TERM", "xterm-256color", "VTE_VERSION", "7600"), "\x1b]777;notify;a,b;c\x1b\\\a"},
		{"tmux", noteEnv("TERM", "screen-256color", "TMUX", "/tmp/t,1,0", "TERM_PROGRAM", "tmux"), "\x1bPtmux;\x1b\x1b]9;a;b: c\x1b\x1b\\\x1b\\\a"},
		{"screen", noteEnv("TERM", "screen"), "\a"},
		{"console", noteEnv("TERM", "linux"), "\a"},
		{"dumb", noteEnv(), "\a"},
	} {
		if got := string(noteSequence(tc.env, "a;b", "c")); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := string(noteSequence(noteEnv("TERM", "xterm", "TERM_PROGRAM", "ghostty"), "4;3", "")); got != "\x1b]9;Sandpit: 4;3\x1b\\" {
		t.Errorf("a number: %q", got)
	}
	if got := noteSequence(noteEnv("TERM", "foot"), "\x1b", ""); got != nil {
		t.Errorf("no text: %q", got)
	}
}

// FuzzNoteSequence checks that the text of a sandbox cannot leave the
// sequence of its notification.
func FuzzNoteSequence(f *testing.F) {
	f.Add("box", "hello")
	f.Add("a;b\x07", "x\x1b]52;c;aGk=\x07\x1b[2J")
	f.Add("9;4;1;50", "\u202e\x9c\x1b\\")
	f.Fuzz(func(t *testing.T, title, body string) {
		for _, env := range []func(string) string{
			noteEnv("TERM", "xterm"), noteEnv("TERM", "foot"), noteEnv("TERM", "xterm-kitty"), noteEnv("TERM", "xterm", "TERM_PROGRAM", "WezTerm"),
		} {
			seq := noteSequence(env, title, body)
			var fl agentstate.Filter
			out, notes := fl.Feed(seq)
			real := 0
			for _, n := range notes {
				if !n.Bell {
					real++
				}
			}
			if want := min(len(seq), 1); real != want || strings.Trim(string(out), "\a") != "" || !fl.Ground() {
				t.Fatalf("title %q body %q: sequence %q gives %d notifications and the output %q", title, body, seq, real, out)
			}
		}
		for _, env := range []func(string) string{noteEnv("TERM", "tmux"), noteEnv("TERM", "linux")} {
			seq := string(noteSequence(env, title, body))
			in := strings.TrimSuffix(strings.TrimSuffix(seq, "\a"), "\x1b\\")
			in = strings.TrimSuffix(strings.TrimPrefix(in, "\x1bPtmux;\x1b\x1b]9;"), "\x1b\x1b\\")
			if strings.ContainsFunc(in, func(r rune) bool { return r < 0x20 || r >= 0x7f && r < 0xa0 }) {
				t.Fatalf("title %q body %q: %q", title, body, seq)
			}
		}
	})
}

// TestAttachNotifications attaches to an agent and checks the path from
// the events of the daemon to the terminal.
func TestAttachNotifications(t *testing.T) {
	old, oldReplay := noteHold, noteReplay
	noteHold, noteReplay = 300*time.Millisecond, 0
	t.Cleanup(func() { noteHold, noteReplay = old, oldReplay })
	h := newHarness(t)
	h.srv.Info.Notifications = &api.NotificationInfo{Events: []string{"waiting-input"}}
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	// The daemon told the user about this wait before the attach.
	h.srv.SetAgentState("box", api.AgentStatus{State: api.AgentStateWaitingInput, Since: time.Now().Add(-time.Minute)})
	h.term.isTerm = true
	h.env["TERM"], h.env["TERM_PROGRAM"] = "xterm-256color", "iTerm.app"
	pr, pw := io.Pipe()
	defer pw.Close()
	h.stdin = pr
	ctx, end := context.WithCancel(context.Background())
	defer end()
	say := make(chan string)
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		for {
			select {
			case s := <-say:
				_, _ = io.WriteString(x.Stdout, s)
			case <-ctx.Done():
				return 0
			}
		}
	}
	done := make(chan int, 1)
	go func() { done <- h.run("attach", "box") }()
	waitUntil(t, "attach reads the events", func() bool { return len(h.srv.RequestsTo("GET", "/v1/events")) == 1 })
	waitUntil(t, "attach reads the sandbox", func() bool { return len(h.srv.RequestsTo("GET", "/v1/system/info")) == 1 })
	waittest.Gone(t, "cli.(*agentNotes).present")
	say <- "\x1b]9;the same wait\a"
	time.Sleep(500 * time.Millisecond)
	h.srv.Publish("notification", "box", notification("finished", "box finished", "All tests pass", "none", true).Data)
	h.srv.Publish("notification", "other", notification("finished", "other finished", "", "none", true).Data)
	say <- "hello"
	waitUntil(t, "the notification of the daemon", func() bool { return strings.Contains(h.out(), "\x1b]9;box finished: All tests pass\x1b\\") })
	h.srv.Publish("agent.state", "box", stateEvent(api.AgentStateWorking).Data)
	// An event of a new state drops the notifications before it. The next
	// event shows that attach has it.
	h.srv.Publish("notification", "box", notification("approval", "box asks", "", "none", true).Data)
	waitUntil(t, "the event of the new state", func() bool { return strings.Contains(h.out(), "\x1b]9;box asks\x1b\\") })
	say <- "\x1b]9;from the agent\a"
	say <- "bye"
	waitUntil(t, "the notification of the agent", func() bool { return strings.Contains(h.out(), "\x1b]9;box: from the agent\x1b\\") })
	end()
	waitEnd(t, done, 0, h)
	if o := h.out(); strings.Contains(o, "other") || strings.Contains(o, "the same wait") || !strings.Contains(o, "hello") || !strings.Contains(o, "bye") || strings.Contains(o, "]9;from") {
		t.Errorf("output %q", o)
	}
	if n := h.srv.NotificationStreams(); n != 0 {
		t.Errorf("attach has %d streams with shows_notifications", n)
	}
}
