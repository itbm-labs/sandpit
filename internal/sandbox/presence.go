package sandbox

import (
	"net"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
)

// The users at the terminals of the agents.
//
// A notification about an agent disturbs a user who looks at this agent.
// Thus the manager keeps, for each sandbox, the terminals that are attached
// to the agent session, with the time of the last key press. It reads the
// input only to find a key press and the focus reports of the terminal. It
// keeps no input.

const (
	// typingTime is how long after a key press a user is at the terminal.
	typingTime = 10 * time.Second
	// focusTime is the same time for a terminal that reports that it has
	// the focus. A focus alone is not sufficient: the user can be away from
	// the computer.
	focusTime = 2 * time.Minute
	// leftTime is the longest time between the end of a program and the end
	// of its terminals.
	leftTime = 2 * time.Second
)

// agentConn is the attach stream of a client to the agent session. The
// attach bridge of the API calls Typed for the input of the client.
type agentConn struct {
	net.Conn
	id string // the sandbox ID
	p  *presence

	// The fields below are guarded by p.mu.
	scan  agentstate.InputScanner
	focus bool
	last  time.Time
}

// Typed reads the input of the user.
func (c *agentConn) Typed(b []byte) {
	now := time.Now()
	c.p.mu.Lock()
	defer c.p.mu.Unlock()
	in := c.scan.Scan(b)
	if in.FocusOut {
		c.focus = false
	}
	if in.FocusIn {
		c.focus = true
	}
	if in.Typed || in.FocusIn {
		c.last = now
	}
}

// Resized tells that the client set the size of its terminal (see useConn).
func (c *agentConn) Resized(cols, rows int) {
	if r, ok := c.Conn.(interface{ Resized(cols, rows int) }); ok {
		r.Resized(cols, rows)
	}
}

// Close closes the stream and forgets the terminal. When the user typed a
// moment ago, it keeps the time (see presence.ended).
func (c *agentConn) Close() error {
	c.p.mu.Lock()
	if _, open := c.p.conns[c.id][c]; open {
		c.p.leave(c.id, leftTerminal{typed: c.last, closed: time.Now()})
	}
	delete(c.p.conns[c.id], c)
	if len(c.p.conns[c.id]) == 0 {
		delete(c.p.conns, c.id)
	}
	c.p.mu.Unlock()
	return c.Conn.Close()
}

// inUse tells if a user is at the terminal. p.mu must be held.
func (c *agentConn) inUse(now time.Time) bool {
	if c.last.IsZero() {
		return false
	}
	d := now.Sub(c.last)
	return d < typingTime || c.focus && d < focusTime
}

// presence has the attached terminals of each sandbox ID.
type presence struct {
	mu    sync.Mutex
	conns map[string]map[*agentConn]struct{}
	// left has the last terminal of each sandbox ID that closed a moment
	// after a key press.
	left map[string]leftTerminal
}

// leftTerminal is a terminal that closed.
type leftTerminal struct {
	typed  time.Time // the last key press
	closed time.Time
}

// leave records a terminal that closed, and drops the old ones. p.mu must
// be held.
func (p *presence) leave(id string, l leftTerminal) {
	for old, o := range p.left {
		if l.closed.Sub(o.typed) >= typingTime {
			delete(p.left, old)
		}
	}
	if l.closed.Sub(l.typed) >= typingTime {
		return
	}
	if p.left == nil {
		p.left = map[string]leftTerminal{}
	}
	p.left[id] = l
}

// ended tells if a user probably ended the agent program, for example with
// "/exit". The end of the program closes its terminals, so inUse does not
// know this user. st is the state of the agent. The end of a task after a
// detach is news for the user.
func (p *presence) ended(id string, st agentstate.Status, now time.Time) bool {
	if st.State != agentstate.Finished && st.State != agentstate.Failed {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.left[id]
	return ok && now.Sub(l.typed) < typingTime &&
		(st.Source == agentstate.SourceProcess || st.Since.Sub(l.closed).Abs() < leftTime)
}

// attach adds the terminal of a client. Its Close removes it.
func (p *presence) attach(id string, st net.Conn) *agentConn {
	c := &agentConn{Conn: st, id: id, p: p}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conns == nil {
		p.conns = map[string]map[*agentConn]struct{}{}
	}
	if p.conns[id] == nil {
		p.conns[id] = map[*agentConn]struct{}{}
	}
	p.conns[id][c] = struct{}{}
	return c
}

func (p *presence) inUse(id string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns[id] {
		if c.inUse(now) {
			return true
		}
	}
	return false
}

// agentInUse implements Manager.AgentInUse.
func (m *manager) agentInUse(key string) bool {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return false
	}
	m.mu.Lock()
	id := e.sb.ID
	m.mu.Unlock()
	now := time.Now()
	if m.present.inUse(id, now) {
		return true
	}
	st := m.runningAgentStatus(e)
	return st != nil && m.present.ended(id, *st, now)
}
