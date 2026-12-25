package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// Usage returns the tokens and the estimated cost of the agents. params can
// be nil.
func (c *Client) Usage(ctx context.Context, params *api.GetUsageParams) (*api.UsageReport, error) {
	resp, err := c.api.GetUsageWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// SandboxBudget returns the budget of a sandbox and its use.
func (c *Client) SandboxBudget(ctx context.Context, sandbox string) (*api.BudgetStatus, error) {
	resp, err := c.api.GetSandboxBudgetWithResponse(ctx, sandbox)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// SetSandboxBudget gives a sandbox its own budget. A budget with no limit
// turns the budget of the settings off for the sandbox.
func (c *Client) SetSandboxBudget(ctx context.Context, sandbox string, b api.Budget) (*api.BudgetStatus, error) {
	resp, err := c.api.PutSandboxBudgetWithResponse(ctx, sandbox, b)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// ResetSandboxBudget removes the budget of a sandbox itself, so that the
// budget of the settings applies.
func (c *Client) ResetSandboxBudget(ctx context.Context, sandbox string) (*api.BudgetStatus, error) {
	resp, err := c.api.DeleteSandboxBudgetWithResponse(ctx, sandbox)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}
