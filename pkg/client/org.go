package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the organisation policy: a signed policy
// bundle with locked rules. Local rules cannot widen it. A change that it
// locks gives an *Error with the code forbidden and the reason
// ReasonOrgLocked. The names in the bundle are untrusted text.

// OrgPolicy gets the state of the organisation policy bundle, its locked
// rules and its constraints. The state none means that the host has no
// organisation policy.
func (c *Client) OrgPolicy(ctx context.Context) (*api.OrgPolicy, error) {
	resp, err := c.api.GetOrgPolicyWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// ReloadOrgPolicy makes the daemon read and check the organisation policy
// bundle now, and returns its new state. A bundle that is not valid gives
// the state invalid: then the daemon refuses new sandboxes and the network
// of the running sandboxes.
func (c *Client) ReloadOrgPolicy(ctx context.Context) (*api.OrgPolicy, error) {
	return withRetry(ctx, func(key string) (*api.OrgPolicy, error) {
		resp, err := c.api.ReloadOrgPolicyWithResponse(ctx, &api.ReloadOrgPolicyParams{IdempotencyKey: &key})
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}
