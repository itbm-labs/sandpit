package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the remote access of the daemon: the remote
// socket for SSH, the TLS listener and the HTTP listener.

// RemoteAccess gets the state of the remote socket, of the TLS listener and
// of the HTTP listener. A daemon of an earlier version gives no Http.
func (c *Client) RemoteAccess(ctx context.Context) (*api.RemoteAccess, error) {
	resp, err := c.api.GetRemoteAccessWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// CreateTLSClient makes a token, and a client certificate that the Sandpit
// CA signs, for the TLS listener of the daemon. The answer has the private
// key of the certificate and the token value. The daemon does not keep
// them. Keep the bundle secret: write it only to a file with the mode
// 0600. When the settings give your own client CA, the daemon cannot sign,
// and the error has the code conflict.
//
// As CreateToken, the call sends no Idempotency-Key, and it does not send
// the request again after a network error.
func (c *Client) CreateTLSClient(ctx context.Context, req api.TLSClientCreate) (*api.TLSClientBundle, error) {
	resp, err := c.api.CreateTLSClientWithResponse(ctx, &api.CreateTLSClientParams{}, req)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON201, resp.HTTPResponse, resp.Body)
}
