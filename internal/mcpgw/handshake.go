package mcpgw

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The start of a session with a stdio server.
//
// The go-sdk sends server/discover first, and sends initialize only after
// an answer. JSON-RPC asks for an answer to each request, but some servers
// ignore the methods that they do not know. For such a server,
// discoverConn answers server/discover in place of the server after
// discoverWait, so that the go-sdk goes on with initialize on the same
// process. The process does not stop: a server that only starts slowly, for
// example because npx downloads its package, keeps its work, and its late
// answer to server/discover goes nowhere.
//
// A server of the present protocol that answers too late can refuse
// initialize. The session then connects one more time, and waits for the
// answer.
const (
	// discoverWait is the time that a stdio server has to answer
	// server/discover.
	discoverWait = 4 * time.Second
	// refusalWait is the time that a server that refused initialize still
	// has to answer server/discover. A server can work on both requests at
	// the same time, and give the two answers in any order.
	refusalWait = time.Second
	// legacyVersion is the version for a server that ignores
	// server/discover. The go-sdk sends no server/discover for it.
	legacyVersion = "2025-11-25"
	// maxHandshakes is the largest number of definitions that a
	// handshakes keeps.
	maxHandshakes = 1024

	methodDiscover   = "server/discover"
	methodInitialize = "initialize"
)

// handshake is what the gateway knows about the start of a session with a
// server.
type handshake int

const (
	// handshakeUnknown: no session started yet.
	handshakeUnknown handshake = iota
	// handshakeLegacy: the server ignores server/discover.
	handshakeLegacy
	// handshakeModern: the server answers server/discover with a result.
	handshakeModern
)

// handshakes remembers the handshake of each definition, so that only the
// first session waits. Its methods are safe for concurrent use. The nil
// value remembers nothing.
type handshakes struct {
	mu sync.Mutex
	m  map[string]knownHandshake
}

// knownHandshake is the handshake of a definition.
type knownHandshake struct {
	def mcpdef.Server
	h   handshake
}

// get returns the handshake of a definition. A definition that changed is a
// new server.
func (k *handshakes) get(srv mcpdef.Server) handshake {
	if k == nil {
		return handshakeUnknown
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if e, ok := k.m[srv.Key()]; ok && e.def.SameSpec(srv) {
		return e.h
	}
	return handshakeUnknown
}

// set keeps the handshake of a definition.
func (k *handshakes) set(srv mcpdef.Server, h handshake) {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil || len(k.m) >= maxHandshakes {
		// The next sessions learn the handshakes again.
		k.m = map[string]knownHandshake{}
	}
	k.m[srv.Key()] = knownHandshake{def: srv.Clone(), h: h}
}

// discoverTransport is the transport of a stdio server with the limit for
// server/discover.
type discoverTransport struct {
	mcp.Transport
	// known is the handshake of the server at the start.
	known handshake
	// wait is the limit for the answer to server/discover.
	wait time.Duration
	// learn gets the handshake of the server. Nil drops it.
	learn func(handshake)

	mu sync.Mutex
	// late tells that the answer to server/discover came too late and that
	// the server then refused initialize.
	late bool
}

// sessionOptions returns the options of the session.
func (t *discoverTransport) sessionOptions() *mcp.ClientSessionOptions {
	if t.known == handshakeLegacy {
		return &mcp.ClientSessionOptions{ProtocolVersion: legacyVersion}
	}
	return nil
}

// again tells if a new connection can help after an error.
func (t *discoverTransport) again() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.late
}

// failed returns the error of a session that did not start. A server that
// refuses the handshake that the gateway remembers can be another program
// now, so the next session looks at it again.
func (t *discoverTransport) failed(err error) error {
	var werr *jsonrpc.Error
	if t.known != handshakeUnknown && errors.As(err, &werr) && t.learn != nil {
		t.learn(handshakeUnknown)
	}
	if t.known == handshakeModern {
		return waitFor(methodDiscover, err)
	}
	return waitFor(methodInitialize, err)
}

// Connect implements mcp.Transport.
func (t *discoverTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	c, err := t.Transport.Connect(ctx)
	if err != nil || t.known != handshakeUnknown {
		return c, err
	}
	dc := &discoverConn{Connection: c, t: t, msgs: make(chan readResult), closed: make(chan struct{}), expired: make(chan struct{})}
	go dc.pump()
	return dc, nil
}

// readResult is the result of one read of a connection.
type readResult struct {
	msg jsonrpc.Message
	err error
}

// discoverConn is a connection that answers server/discover in place of a
// server that does not answer it in time. The go-sdk calls Read from one
// goroutine, and Write from any goroutine.
type discoverConn struct {
	mcp.Connection
	t    *discoverTransport
	msgs chan readResult

	closeOnce sync.Once
	closed    chan struct{}

	// expired closes when the server did not answer in time.
	expired chan struct{}

	mu sync.Mutex
	// discover and initialize are the IDs of the requests. The zero ID
	// tells that the request was not sent.
	discover, initialize jsonrpc.ID
	timer                *time.Timer
	// skipped tells that Read answered server/discover. result tells that
	// the server answered it with a result, and answered that it answered
	// it in any way.
	skipped, answered, result bool
	// refused tells that the server refused initialize.
	refused bool

	// next is a message for the next Read, or nil, and held tells that a
	// Read held a refusal of initialize. Only Read uses them.
	next *readResult
	held bool
}

// pump reads the messages of the server until an error, so that Read can
// stop its wait for the limit.
func (c *discoverConn) pump() {
	for {
		msg, err := c.Connection.Read(context.Background())
		select {
		case c.msgs <- readResult{msg: msg, err: err}:
		case <-c.closed:
			return
		}
		if err != nil {
			return
		}
	}
}

// Read implements mcp.Connection.
func (c *discoverConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	if r := c.next; r != nil {
		c.next = nil
		return r.msg, r.err
	}
	// held is a refusal of initialize that came before the answer to
	// server/discover. The go-sdk ends the session when it gets it.
	var held jsonrpc.Message
	var end <-chan time.Time
	for {
		c.mu.Lock()
		expired := c.expired
		if c.skipped || c.answered {
			expired = nil
		}
		c.mu.Unlock()
		select {
		case r := <-c.msgs:
			drop := r.err == nil && c.drop(r.msg)
			switch {
			case held != nil:
				if !drop {
					c.next = &r
				}
				return held, nil
			case drop:
			case r.err == nil && !c.held && c.refusedFirst():
				c.held = true
				held, end = r.msg, time.After(refusalWait)
			default:
				return r.msg, r.err
			}
		case <-end:
			return held, nil
		case <-expired:
			c.mu.Lock()
			c.skipped = true
			id := c.discover
			c.mu.Unlock()
			return &jsonrpc.Response{ID: id, Error: &jsonrpc.Error{
				Code:    jsonrpc.CodeMethodNotFound,
				Message: fmt.Sprintf("the MCP server did not answer %s in %s", methodDiscover, c.t.wait),
			}}, nil
		case <-c.closed:
			return nil, io.EOF
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// refusedFirst tells if the server refused initialize and has not answered
// server/discover.
func (c *discoverConn) refusedFirst() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused && c.skipped && !c.answered
}

// drop looks at a message of the server, and tells if the go-sdk must not
// get it: the late answer to server/discover.
func (c *discoverConn) drop(msg jsonrpc.Message) bool {
	resp, ok := msg.(*jsonrpc.Response)
	if !ok || !resp.ID.IsValid() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch resp.ID {
	case c.discover:
		if c.answered {
			return false
		}
		c.answered = true
		c.result = resp.Error == nil
		if c.timer != nil {
			c.timer.Stop()
		}
		if c.result {
			c.learn(handshakeModern)
		}
		c.setLate()
		return c.skipped
	case c.initialize:
		c.refused = resp.Error != nil
		if c.skipped && !c.refused && !c.answered {
			c.learn(handshakeLegacy)
		}
		c.setLate()
	}
	return false
}

// setLate sets late of the transport when the server gave a result for
// server/discover too late, and refused initialize. The caller holds mu.
func (c *discoverConn) setLate() {
	if c.skipped && c.refused && c.result {
		c.t.mu.Lock()
		c.t.late = true
		c.t.mu.Unlock()
	}
}

// learn passes the handshake of the server on.
func (c *discoverConn) learn(h handshake) {
	if c.t.learn != nil {
		c.t.learn(h)
	}
}

// Write implements mcp.Connection.
func (c *discoverConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if req, ok := msg.(*jsonrpc.Request); ok && req.ID.IsValid() {
		c.mu.Lock()
		switch req.Method {
		case methodDiscover:
			// A second server/discover asks for another version. A server
			// that answered the first one knows the method.
			if !c.discover.IsValid() {
				c.discover = req.ID
				expired := c.expired
				c.timer = time.AfterFunc(c.t.wait, func() { close(expired) })
			}
		case methodInitialize:
			c.initialize = req.ID
		}
		c.mu.Unlock()
	}
	return c.Connection.Write(ctx, msg)
}

// DropResponse passes the drop of the answer to a cancelled request of the
// server to the connection.
func (c *discoverConn) DropResponse(id jsonrpc.ID) {
	if d, ok := c.Connection.(interface{ DropResponse(jsonrpc.ID) }); ok {
		d.DropResponse(id)
	}
}

// Close implements mcp.Connection.
func (c *discoverConn) Close() error {
	c.closeOnce.Do(func() {
		close(c.closed)
		c.mu.Lock()
		if c.timer != nil {
			c.timer.Stop()
		}
		c.mu.Unlock()
	})
	return c.Connection.Close()
}

// waitError is the error of a request that a server did not answer in time.
// It names the method.
type waitError struct {
	method string
	err    error
}

func (e *waitError) Error() string { return fmt.Sprintf("no answer to %s: %v", e.method, e.err) }

func (e *waitError) Unwrap() error { return e.err }

// waitFor adds the method to the error of a request that ran out of time.
// It keeps the method of an earlier step, for example initialize.
func waitFor(method string, err error) error {
	var we *waitError
	if err == nil || errors.As(err, &we) || !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &waitError{method: method, err: err}
}

// noAnswer returns the text for a server that did not answer in time. who
// names the server.
func noAnswer(who string, err error, timeout time.Duration) string {
	var we *waitError
	if errors.As(err, &we) {
		return fmt.Sprintf("%s did not answer the request %s in %s.", who, we.method, timeout)
	}
	return fmt.Sprintf("%s did not answer in %s.", who, timeout)
}
