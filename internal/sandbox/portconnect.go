package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// Connections of an API client to a port of a sandbox.
//
// A client, for example "sandpit port forward", asks the daemon for a
// connection to a TCP port on the loopback address of the guest (DialPort).
// The daemon opens one guestproto.OpPortForward stream for it, as for a
// connection to a published port. It opens no port on the host. A client that
// can do this can also run commands in the sandbox (the scope run).

// MaxPortConns is the largest number of open connections of API clients to
// the ports of one running sandbox.
const MaxPortConns = 128

// noListenerText is the text of a guest agent for a port with no server. The
// text comes from the guest, and it selects only the words of the error.
const noListenerText = "nothing listens on"

// CheckPortConnect tells if DialPort can work for the sandbox now: the
// sandbox runs, and its guest agent can forward ports. It does not connect to
// a port.
func (m *Manager) CheckPortConnect(ctx context.Context, key string) error {
	_, rt, xerr := m.impl.portRuntime(key)
	if xerr != nil {
		return xerr
	}
	if _, err := rt.forwardClient(ctx); err != nil {
		return portConnectError(rt.name, 0, err)
	}
	return nil
}

// DialPort opens a connection to the TCP port port on the loopback address of
// a running sandbox. The caller closes it. The end of ctx stops the dial; it
// does not close a connection that DialPort returned.
//
// A sandbox that does not run gives CodeConflict. A port with no server gives
// CodeConflict with ReasonPortClosed. A sandbox with MaxPortConns open
// connections gives CodeTooManyRequests. A guest agent that cannot forward
// ports gives CodeUnavailable.
func (m *Manager) DialPort(ctx context.Context, key string, port uint16) (portfwd.GuestConn, error) {
	c, xerr := m.impl.dialPort(ctx, key, port)
	if xerr != nil {
		return nil, xerr
	}
	return c, nil
}

func (m *manager) portRuntime(key string) (*entry, *runtime, *Error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, nil, xerr
	}
	rt, xerr := m.guestRuntime(e)
	return e, rt, xerr
}

func (m *manager) dialPort(ctx context.Context, key string, port uint16) (portfwd.GuestConn, *Error) {
	e, rt, xerr := m.portRuntime(key)
	if xerr != nil {
		return nil, xerr
	}
	if port == 0 {
		return nil, errInvalid("Give a port from 1 to 65535.", "the port of the sandbox must not be 0")
	}
	if rt.portConns.Add(1) > MaxPortConns {
		rt.portConns.Add(-1)
		return nil, newError(CodeTooManyRequests, "Close some connections, and try again.",
			"sandbox %s has %d open connections to its ports from clients, the limit", rt.name, MaxPortConns)
	}
	ctx, cancel := context.WithTimeout(ctx, portfwd.DialTimeout)
	defer cancel()
	g, err := rt.DialGuestPort(ctx, port)
	if err != nil {
		rt.portConns.Add(-1)
		return nil, portConnectError(rt.name, port, err)
	}
	done := m.use(e)
	c := &portConn{GuestConn: g}
	c.done = sync.OnceFunc(func() {
		rt.portConns.Add(-1)
		done()
	})
	// The end of the runtime ends the stream of the guest too. This also
	// ends a stream that a guest agent keeps. The connection gives its place
	// back here, because a client that does not read can delay the Close, and
	// the sandbox would stay in use after its next start.
	c.stop = context.AfterFunc(rt.ctx, func() {
		_ = g.Close()
		c.done()
	})
	return c, nil
}

// portConnectError converts an error of rt.DialGuestPort. Its text can come
// from the guest, and went through cleanText.
func portConnectError(name string, port uint16, err error) *Error {
	var xerr *Error
	switch {
	case errors.As(err, &xerr):
		if xerr.Code == CodeConflict && xerr.Hint == oldGuestHint {
			return newError(CodeUnavailable, xerr.Hint, "%s", xerr.Message)
		}
		return xerr
	case errors.Is(err, backend.ErrNotRunning):
		return errNotRunning(name)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return newError(CodeUnavailable, "Check the sandbox: sandpit inspect "+name,
			"the guest agent of sandbox %s did not connect to port %d in time", name, port)
	case strings.Contains(err.Error(), noListenerText):
		return &Error{Code: CodeConflict, Reason: ReasonPortClosed,
			Message: fmt.Sprintf("no server listens on port %d in sandbox %s", port, name),
			Hint:    "Start the server in the sandbox. It must listen on 127.0.0.1 or on all addresses (0.0.0.0)."}
	}
	return newError(CodeUnavailable, "Check the sandbox: sandpit inspect "+name,
		"cannot connect to port %d in sandbox %s: %s", port, name, cleanText(err.Error(), maxErrText))
}

// portConn is an open connection. Close gives its place back.
type portConn struct {
	portfwd.GuestConn
	stop func() bool
	done func()
}

func (c *portConn) Close() error {
	defer c.done()
	c.stop()
	return c.GuestConn.Close()
}
