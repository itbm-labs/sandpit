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

// Close closes the stream and forgets the terminal.
func (c *agentConn) Close() error {
	c.p.mu.Lock()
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
	return m.present.inUse(id, time.Now())
}
