package sandbox

import (
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// startStateBox starts a sandbox whose guest writes the raw frames of the
// channel to the OpAgentState call. An empty frame ends the call.
func startStateBox(te *testEnv, name string, features ...string) (*Sandbox, chan []byte) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(te.t, name)})
	frames := make(chan []byte, 1000)
	g := te.drv.guest(sb.ID)
	g.setForward(features, nil)
	g.mu.Lock()
	g.agentState = func(st net.Conn) {
		gone := make(chan struct{})
		go func() { _, _ = io.Copy(io.Discard, st); close(gone) }()
		for {
			select {
			case f := <-frames:
				if len(f) == 0 {
					return
				}
				if _, err := st.Write(f); err != nil {
					return
				}
			case <-gone:
				return
			}
		}
	}
	g.mu.Unlock()
	te.mustOp(te.m.Start(bg, sb.Name))
	return te.get(sb.Name), frames
}

func jsonFrame(s string) []byte { return rawFrame(uint32(len(s)), []byte(s)) }

func (te *testEnv) waitAgentState(name string, want agentstate.State) *agentstate.Status {
	te.t.Helper()
	var st *agentstate.Status
	eventually(te.t, "the agent state "+string(want), func() bool {
		st = te.get(name).AgentStatus
		return st != nil && st.State == want
	})
	return st
}

func TestAgentStateLoop(t *testing.T) {
	te := newTestEnv(t)
	sub := te.bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeAgentState}}, 100)
	defer sub.Close()
	sb, frames := startStateBox(te, "app", guestproto.FeatureAgentState)
	if sb.AgentStatus != nil {
		t.Fatalf("a state before the first frame: %+v", sb.AgentStatus)
	}
	frames <- jsonFrame(`{"state":"working","source":"hook","age_ms":60000,"seq":2}`)
	first := te.waitAgentState("claude-app", agentstate.Working)
	if age := time.Since(first.Since); age < 55*time.Second || age > 90*time.Second {
		t.Errorf("the state has the age %v", age)
	}
	frames <- jsonFrame(`{"state":"waiting-permission","source":"hook","message":"Permission\u001b[2J to\u202e use\nBash","age_ms":-5,"seq":3}`)
	st := te.waitAgentState("claude-app", agentstate.WaitingPermission)
	if st.Message != "Permission [2J to use" || st.Since.After(time.Now()) || st.Guess {
		t.Errorf("status %+v", st)
	}
	// List has it too.
	if l := te.m.List(bg, ListFilter{}); len(l) != 1 || l[0].AgentStatus == nil || l[0].AgentStatus.State != agentstate.WaitingPermission {
		t.Errorf("list %+v", l)
	}
	if got, ok := te.m.AgentStatus("claude-app"); !ok || got != *st {
		t.Errorf("AgentStatus %+v, %v", got, ok)
	}
	// The next call after the end of the stream gives the same state again,
	// with a small difference of the time. This is no change.
	frames <- nil
	frames <- jsonFrame(`{"state":"waiting-permission","source":"hook","message":"Permission [2J to use","age_ms":900,"seq":3}`)
	frames <- jsonFrame(`{"state":"finished","source":"terminal","guess":true,"age_ms":0,"seq":4}`)
	te.waitAgentState("claude-app", agentstate.Finished)
	// The daemon sends the event after the list has the state.
	eventually(t, "the event of each change", func() bool { return len(sub.C) >= 3 })
	var got []string
	for len(sub.C) > 0 {
		e := (<-sub.C).Data.(events.AgentStateEvent)
		got = append(got, e.Previous+">"+e.State)
		if e.Sandbox != "claude-app" || e.Agent != "claude" {
			t.Errorf("event %+v", e)
		}
	}
	if want := []string{">working", "working>waiting-permission", "waiting-permission>finished"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}

	// A sandbox that does not run has no state.
	te.mustOp(te.m.Stop(bg, "claude-app", 0))
	if st := te.get("claude-app").AgentStatus; st != nil {
		t.Errorf("the state after the stop: %+v", st)
	}
	if _, ok := te.m.AgentStatus("claude-app"); ok {
		t.Error("AgentStatus after the stop")
	}
	if _, ok := te.m.AgentStatus("none"); ok {
		t.Error("AgentStatus of no sandbox")
	}
}

func TestAgentStateBadFrames(t *testing.T) {
	te := newTestEnv(t)
	_, frames := startStateBox(te, "app", guestproto.FeatureAgentState)
	seq := 0
	for _, bad := range [][]byte{
		rawFrame(1<<30, nil),
		jsonFrame("null"),
		jsonFrame(`{"state":"root","source":"hook","seq":1}`),
		jsonFrame(`{"state":"working","source":"daemon","seq":1}`),
		jsonFrame(`{"state":"working","source":"hook","seq":-1}`),
		jsonFrame(`{"state":"working","source":"hook","seq":1,"message":"` + strings.Repeat("a", 5000) + `"}`),
	} {
		frames <- bad
		frames <- nil // the guest must not write to a stream that ends
		// The daemon makes a new call.
		for _, s := range []string{"working", "idle"} {
			seq++
			frames <- jsonFrame(`{"state":"` + s + `","source":"hook","age_ms":0,"seq":` + itoa(seq) + `}`)
			te.waitAgentState("claude-app", agentstate.State(s))
		}
	}
}

// A guest that changes its state all the time does not fill the event bus.
func TestAgentStateFlood(t *testing.T) {
	te := newTestEnv(t)
	sub := te.bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeAgentState}}, 2000)
	defer sub.Close()
	_, frames := startStateBox(te, "app", guestproto.FeatureAgentState)
	start := time.Now()
	for i := range 900 {
		s := "working"
		if i%2 == 0 {
			s = "idle"
		}
		frames <- jsonFrame(`{"state":"` + s + `","source":"hook","age_ms":0,"seq":` + itoa(i+1) + `}`)
	}
	time.Sleep(500 * time.Millisecond)
	if n, most := len(sub.C), int(time.Since(start)/agentStatePause)+2; n > most {
		t.Errorf("%d events, want at most %d", n, most)
	}
}

// TestAgentStateWarning: a guest agent that ends each call gives a warning
// in the log. While the sandbox stops, that is normal.
func TestAgentStateWarning(t *testing.T) {
	var logs syncBuffer
	te := newTestEnv(t, func(_ *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	})
	_, good := startStateBox(te, "good", guestproto.FeatureAgentState)
	_, bad := startStateBox(te, "bad", guestproto.FeatureAgentState)
	te.mi.mustRuntime(t, "claude-good").stopping.Store(true)
	for range agentStateWarnFailures {
		good <- nil
		bad <- nil
	}
	eventually(t, "the last call", func() bool { return len(good) == 0 && len(bad) == 0 })
	eventually(t, "the warning", func() bool { return strings.Contains(logs.String(), "sandbox=claude-bad") })
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(logs.String(), "sandbox=claude-good") {
		t.Errorf("a warning for a sandbox that stops:\n%s", logs.String())
	}
}

// An old guest agent does not tell the state, and gets no call for it.
func TestAgentStateOldGuest(t *testing.T) {
	te := newTestEnv(t)
	sb, frames := startStateBox(te, "app", guestproto.FeaturePortForward)
	frames <- jsonFrame(`{"state":"working","source":"hook","age_ms":0,"seq":1}`)
	time.Sleep(300 * time.Millisecond)
	if len(frames) != 1 || te.get("claude-app").AgentStatus != nil {
		t.Errorf("the daemon asked an old guest for the state")
	}
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.reqs {
		if r.Op == guestproto.OpAgentState {
			t.Error("an OpAgentState call to an old guest")
		}
	}
}

func TestAgentPresence(t *testing.T) {
	te := newTestEnv(t)
	sb, _ := startStateBox(te, "app", guestproto.FeatureAgentState)
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	g.attach = func(_ guestproto.Request, st net.Conn) { _, _ = io.Copy(io.Discard, st) }
	g.mu.Unlock()
	x, err := te.m.Exec(bg, sb.Name, ExecRequest{Agent: true, TTY: true, Stdin: true})
	if err != nil {
		t.Fatal(err)
	}
	st, err := te.m.Attach(bg, x.ID)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := st.(interface{ Typed([]byte) })
	if !ok {
		t.Fatal("the stream of the agent takes no input of the user")
	}
	inUse := func(want bool, what string) {
		t.Helper()
		if got := te.m.AgentInUse("claude-app"); got != want {
			t.Errorf("%s: in use %v", what, got)
		}
	}
	// age makes the last key press older.
	age := func(d time.Duration) {
		p := &te.m.impl.present
		p.mu.Lock()
		defer p.mu.Unlock()
		for c := range p.conns[sb.ID] {
			c.last = c.last.Add(-d)
		}
	}
	inUse(false, "an attach with no key")
	c.Typed([]byte("\x1b[?1;2c")) // an answer of the terminal
	inUse(false, "an answer of the terminal")
	c.Typed([]byte("y"))
	inUse(true, "a key")
	age(typingTime)
	inUse(false, "a key some time ago")
	c.Typed([]byte("\x1b[I"))
	age(typingTime)
	inUse(true, "the focus")
	age(focusTime)
	inUse(false, "a user who went away")
	c.Typed([]byte("y\x1b[O"))
	age(typingTime)
	inUse(false, "another window has the focus")
	c.Typed([]byte("y"))
	st.Close()
	st.Close()
	inUse(false, "after the detach")
	if n := len(te.m.impl.present.conns); n != 0 {
		t.Errorf("%d sandboxes with terminals", n)
	}
	if te.m.AgentInUse("none") {
		t.Error("no sandbox is in use")
	}
}
