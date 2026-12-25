package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/wsstream"
)

// This file has the connections to a TCP port of a sandbox. The daemon
// carries the bytes of each connection over a WebSocket and opens no port on
// its host, so a client on another computer can reach a server in the
// sandbox. "sandpit port forward" uses these calls.

// PortConn is a connection to a TCP port of a sandbox. After a deadline
// (SetDeadline), the connection is not usable.
type PortConn interface {
	net.Conn
	// CloseWrite tells the server in the sandbox that no more data comes, as
	// net.TCPConn.CloseWrite does. Read still gives the data of the server.
	CloseWrite() error
}

// DialPort connects to the TCP port port on the loopback address of a running
// sandbox. The port needs no published port. A token needs the scope run.
//
// A port with no server gives an *Error with the code conflict and the reason
// port_closed. A sandbox that does not run gives the code conflict. A sandbox
// with 128 open connections of this call gives the code too_many_requests. An
// old guest agent gives the code unavailable: stop and start the sandbox. For
// a daemon that is too old for the call, IsOldDaemon is true.
//
// Read returns io.EOF after the server closed its side. A connection that the
// server resets gives another error. ctx limits only the dial, as with
// net.Dialer.DialContext. Close the connection when you are done: with no
// CloseWrite before, and before the end of the data of the server, Close
// resets the connection.
func (c *Client) DialPort(ctx context.Context, id string, port int) (PortConn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("the port must be from 1 to 65535, not %d", port)
	}
	u := c.wsURL(fmt.Sprintf("/v1/sandboxes/%s/guest-ports/%d/connect", url.PathEscape(id), port))
	hdr := http.Header{}
	if c.userAgent != "" {
		hdr.Set("User-Agent", c.userAgent)
	}
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.hc, HTTPHeader: hdr})
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, readError(resp)
		}
		return nil, c.transportErr(err)
	}
	return wsstream.New(context.WithoutCancel(ctx), conn), nil
}

// CheckPortConnect tells if DialPort can work for the sandbox now: the daemon
// knows the call, the sandbox runs, and its guest agent can forward ports. It
// does not connect to a port, so it does not tell if a server listens. The
// errors are those of DialPort.
func (c *Client) CheckPortConnect(ctx context.Context, id string) error {
	// The daemon checks the sandbox, and then refuses a request with no
	// WebSocket upgrade.
	resp, err := c.api.ConnectSandboxPortWithResponse(ctx, id, 1)
	if err != nil {
		return c.transportErr(err)
	}
	err = responseError(resp.HTTPResponse, resp.Body)
	var e *Error
	if errors.As(err, &e) && e.Code == CodeInvalid {
		return nil
	}
	return err
}
