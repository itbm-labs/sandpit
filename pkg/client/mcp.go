package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the MCP gateway: the MCP server definitions,
// their OAuth logins on the host, and the MCP state of a sandbox. scope is
// "global" or a sandbox name. The tool names and descriptions come from
// the MCP servers, so they are untrusted. Show them only as escaped text.

// ListMCPServers lists the MCP server definitions. params can be nil.
func (c *Client) ListMCPServers(ctx context.Context, params *api.ListMcpServersParams) ([]api.McpServer, error) {
	resp, err := c.api.ListMcpServersWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// MCPServer gets one MCP server definition.
func (c *Client) MCPServer(ctx context.Context, scope, name string) (*api.McpServer, error) {
	resp, err := c.api.GetMcpServerWithResponse(ctx, scope, name)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// PutMCPServer makes an MCP server definition, or replaces it. A
// definition from the API is approved at once. The daemon pulls the image
// of a stdio server in the background. A change of spec.Forward needs a
// new approval.
func (c *Client) PutMCPServer(ctx context.Context, scope, name string, spec api.McpServerSpec) (*api.McpServer, error) {
	return withRetry(ctx, func(key string) (*api.McpServer, error) {
		resp, err := c.api.PutMcpServerWithResponse(ctx, scope, name, &api.PutMcpServerParams{IdempotencyKey: &key}, spec)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// DeleteMCPServer removes an MCP server definition. The daemon also stops
// and removes the helper sandboxes of the server, and removes its OAuth
// tokens.
func (c *Client) DeleteMCPServer(ctx context.Context, scope, name string) error {
	resp, err := c.api.DeleteMcpServerWithResponse(ctx, scope, name)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// ApproveMCPServer approves an MCP server definition. The gateway never
// serves a server that is not approved.
func (c *Client) ApproveMCPServer(ctx context.Context, scope, name string) (*api.McpServer, error) {
	return withRetry(ctx, func(key string) (*api.McpServer, error) {
		resp, err := c.api.ApproveMcpServerWithResponse(ctx, scope, name, &api.ApproveMcpServerParams{IdempotencyKey: &key})
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// StartMCPLogin starts the operation of the OAuth login of a remote MCP
// server on the host (the kind mcp.login). The tokens stay on the host.
// The Login field of the operation tells what to do, as for
// StartSecretLogin: give the code of a manual login with
// SubmitOperationCode. Use Wait to wait for the end of the login, and
// CancelOperation to stop it.
func (c *Client) StartMCPLogin(ctx context.Context, scope, name string, req api.McpLoginRequest) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.StartMcpLoginWithResponse(ctx, scope, name, &api.StartMcpLoginParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
	})
}

// DeleteMCPLogin removes the OAuth tokens of a remote MCP server.
func (c *Client) DeleteMCPLogin(ctx context.Context, scope, name string) error {
	resp, err := c.api.DeleteMcpLoginWithResponse(ctx, scope, name)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// SandboxMCP gets the MCP servers that a sandbox can use, with their
// state. With tools, the daemon also lists the tools of each server that
// is ready, which can take up to 30 seconds.
func (c *Client) SandboxMCP(ctx context.Context, id string, tools bool) (*api.SandboxMcp, error) {
	params := &api.GetSandboxMcpParams{}
	if tools {
		params.Tools = &tools
	}
	resp, err := c.api.GetSandboxMcpWithResponse(ctx, id, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}
