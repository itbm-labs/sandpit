package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the API tokens. A token gives a client the
// scope read, run or admin. All three calls need the scope admin.

// ListTokens lists the API tokens. No answer has a token value.
func (c *Client) ListTokens(ctx context.Context) ([]api.Token, error) {
	resp, err := c.api.ListTokensWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// CreateToken makes an API token and returns it with its value. This is
// the only time that the daemon gives the value: it keeps only a hash.
// Keep the value secret, and do not write it to a log.
//
// The call sends no Idempotency-Key, and it does not send the request
// again after a network error. The daemon does not keep the answer, so a
// second request makes a second token. The Go HTTP transport can send a
// request with an Idempotency-Key again by itself, so the call does not
// set the header. After a network error, list the tokens and remove the
// token that you cannot use.
func (c *Client) CreateToken(ctx context.Context, req api.TokenCreate) (*api.TokenCreated, error) {
	resp, err := c.api.CreateTokenWithResponse(ctx, &api.CreateTokenParams{}, req)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON201, resp.HTTPResponse, resp.Body)
}

// DeleteToken revokes an API token. id is the token ID or name. The token
// stops at once, also for requests that use it now.
func (c *Client) DeleteToken(ctx context.Context, id string) error {
	resp, err := c.api.DeleteTokenWithResponse(ctx, id)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}
