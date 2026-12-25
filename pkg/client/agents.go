package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the agents: the built-in agents of Sandpit and
// the agent files of the user.

// ListAgents lists the agents that a create can name, sorted by name.
func (c *Client) ListAgents(ctx context.Context) ([]api.AgentInfo, error) {
	resp, err := c.api.ListAgentsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// Agent gets one agent. For an agent of the user, Definition is the text of
// the agent file. An unknown agent gives an *Error with the code not_found.
func (c *Client) Agent(ctx context.Context, name string) (*api.AgentInfo, error) {
	resp, err := c.api.GetAgentWithResponse(ctx, name)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// AddAgent adds an agent from the text of an agent file. Without
// add.Replace, an agent file with the same name gives an *Error with the
// code conflict. The sandboxes that exist do not change.
func (c *Client) AddAgent(ctx context.Context, add api.AgentAdd) (*api.AgentInfo, error) {
	return withRetry(ctx, func(key string) (*api.AgentInfo, error) {
		resp, err := c.api.AddAgentWithResponse(ctx, &api.AddAgentParams{IdempotencyKey: &key}, add)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON201, resp.HTTPResponse, resp.Body)
	})
}

// RemoveAgent removes the agent file of an agent. A built-in agent that the
// file changed is then as Sandpit has it. The sandboxes that exist do not
// change.
func (c *Client) RemoveAgent(ctx context.Context, name string) error {
	resp, err := c.api.RemoveAgentWithResponse(ctx, name)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// CheckModel checks the model server that a new sandbox of an agent gets, and
// makes no sandbox. The error is the error of a create: the code unavailable
// when the server does not answer, and invalid_argument when it does not have
// the model. An older daemon gives an *Error with the HTTP status 404.
func (c *Client) CheckModel(ctx context.Context, check api.ModelCheck) (*api.ModelCheckResult, error) {
	resp, err := c.api.CheckModelWithResponse(ctx, check)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}
