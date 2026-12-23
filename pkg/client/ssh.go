package client

import (
	"context"
	"net"
	"net/http"
	"net/url"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the SSH endpoint of a sandbox. The guest
// agent of the sandbox is the SSH server. The daemon carries the bytes of
// each SSH connection over a WebSocket, and it does not read them: the SSH
// protocol encrypts them from end to end between the SSH client and the
// guest agent.

// SandboxSSH gets the SSH endpoint of a sandbox: the SSH users and the
// public host key of the SSH server in the guest agent. Check the host key
// of each connection against this key.
func (c *Client) SandboxSSH(ctx context.Context, id string) (*api.SSHEndpoint, error) {
	resp, err := c.api.GetSandboxSSHWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// DialSSH opens an SSH connection to a sandbox. It returns a net.Conn that
// carries the bytes of one SSH connection, as WebSocket binary messages.
// Give the connection to an SSH client, for example
// golang.org/x/crypto/ssh.NewClientConn.
//
// A sandbox that does not run gives an *Error with the code conflict. An
// old guest agent, or a sandbox with 32 open SSH connections, gives the
// code unavailable: for an old guest agent, stop and start the sandbox.
//
// As with net.Dialer.DialContext, ctx limits only the dial: when DialSSH
// has returned, the end of ctx does not close the connection. Close the
// connection when you are done.
func (c *Client) DialSSH(ctx context.Context, id string) (net.Conn, error) {
	u := c.wsURL("/v1/sandboxes/" + url.PathEscape(id) + "/ssh/connect")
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
