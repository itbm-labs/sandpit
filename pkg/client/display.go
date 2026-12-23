package client

import (
	"context"
	"net"
	"net/http"
	"net/url"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the display of a sandbox. A sandbox made
// with a display (sandpit run --display) has a virtual X server with a VNC
// server in the guest. The daemon carries the bytes of each VNC viewer
// connection over a WebSocket, and it does not read them.
//
// The guest VNC server asks for no password: the daemon is the only way
// in, and the API token or the local socket controls who can connect. A
// program that gives the connection to a VNC viewer on the host must keep
// the viewer port private, or add its own password. "sandpit display"
// does this: it asks the viewer for a one-time password.

// SandboxDisplay gets the display of a sandbox: the screen size, the state
// of the VNC server in the guest and the number of open viewers. A sandbox
// with no display gives Enabled false and the state off.
func (c *Client) SandboxDisplay(ctx context.Context, id string) (*api.SandboxDisplay, error) {
	resp, err := c.api.GetSandboxDisplayWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// DialDisplay opens a VNC viewer connection to the display of a sandbox.
// It returns a net.Conn that carries the bytes of one RFB connection (RFC
// 6143), as WebSocket binary messages. The guest VNC server offers the
// security type None.
//
// A sandbox with no display gives an *Error with the code conflict and
// the reason display_off. A sandbox that does not run gives the code
// conflict. A sandbox with 4 open viewers gives the code
// too_many_requests. An organisation policy that does not allow the
// display gives the code forbidden and the reason org_locked. A VNC
// server that is not ready, or an old guest agent, gives the code
// unavailable.
//
// As with net.Dialer.DialContext, ctx limits only the dial: when
// DialDisplay has returned, the end of ctx does not close the connection.
// Close the connection when you are done.
func (c *Client) DialDisplay(ctx context.Context, id string) (net.Conn, error) {
	u := c.wsURL("/v1/sandboxes/" + url.PathEscape(id) + "/display/connect")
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
	return websocket.NetConn(context.WithoutCancel(ctx), conn, websocket.MessageBinary), nil
}
