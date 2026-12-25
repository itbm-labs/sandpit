package sandbox

import (
	"io"
	"net"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// TestUserEndsTheAgent: a user who ends the agent program at its terminal
// knows it. The terminal closes before the notifier looks for the user.
func TestUserEndsTheAgent(t *testing.T) {
	te := newTestEnv(t)
	sb, frames := startStateBox(te, "app", guestproto.FeatureAgentState)
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	g.attach = func(_ guestproto.Request, st net.Conn) { _, _ = io.Copy(io.Discard, st) }
	g.mu.Unlock()
	attach := func(keys string) net.Conn {
		t.Helper()
		x, err := te.m.Exec(bg, sb.Name, ExecRequest{Agent: true, TTY: true, Stdin: true})
		if err != nil {
			t.Fatal(err)
		}
		st, err := te.m.Attach(bg, x.ID)
		if err != nil {
			t.Fatal(err)
		}
		st.(interface{ Typed([]byte) }).Typed([]byte(keys))
		return st
	}
	inUse := func(want bool, what string) {
		t.Helper()
		if got := te.m.AgentInUse(sb.Name); got != want {
			t.Errorf("%s: in use %v", what, got)
		}
	}
	// age makes the end of the last terminal older.
	age := func(d time.Duration) {
		p := &te.m.impl.present
		p.mu.Lock()
		defer p.mu.Unlock()
		l := p.left[sb.ID]
		p.left[sb.ID] = leftTerminal{typed: l.typed.Add(-d), closed: l.closed.Add(-d)}
	}

	attach("/exit\r").Close()
	frames <- jsonFrame(`{"state":"finished","source":"process","age_ms":0,"seq":3}`)
	te.waitAgentState(sb.Name, agentstate.Finished)
	inUse(true, "the user ended the program")
	age(typingTime)
	inUse(false, "a program that ended long after the last key")

	// The user detached, and the agent goes on.
	attach("y").Close()
	frames <- jsonFrame(`{"state":"waiting-permission","source":"hook","age_ms":0,"seq":4}`)
	te.waitAgentState(sb.Name, agentstate.WaitingPermission)
	inUse(false, "a wait after a detach")
	age(leftTime + time.Second)
	frames <- jsonFrame(`{"state":"finished","source":"hook","age_ms":0,"seq":5}`)
	te.waitAgentState(sb.Name, agentstate.Finished)
	inUse(false, "the end of a task after a detach")

	// The end of the task is known only when the program ends.
	frames <- jsonFrame(`{"state":"working","source":"hook","age_ms":0,"seq":6}`)
	te.waitAgentState(sb.Name, agentstate.Working)
	st := attach("/exit\r")
	frames <- jsonFrame(`{"state":"finished","source":"hook","age_ms":0,"seq":7}`)
	te.waitAgentState(sb.Name, agentstate.Finished)
	st.Close()
	inUse(true, "the end of the task and of the program")

	// The user had the focus, but pressed no key for a long time.
	st = attach("\x1b[I")
	st.(*agentConn).last = time.Now().Add(-typingTime)
	st.Close()
	if n := len(te.m.impl.present.left); n != 1 {
		t.Errorf("the manager keeps %d terminals that closed", n)
	}
	age(time.Minute)
	attach("").Close()
	if n := len(te.m.impl.present.left); n != 0 {
		t.Errorf("the manager keeps %d old terminals", n)
	}
}
