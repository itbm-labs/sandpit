package client

import (
	"context"
	"net/http"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestMCPShapes checks the requests of the MCP server calls.
func TestMCPShapes(t *testing.T) {
	server := api.McpServer{Name: ptr("github"), Scope: ptr("global"), Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example/github"), Approved: ptr(true)}
	runShapes(t, []shapeCase{
		{
			name: "ListMCPServers", method: http.MethodGet, path: "/v1/mcp/servers", query: "scope=global&sandbox=sb1",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.ListMCPServers(ctx, &api.ListMcpServersParams{Scope: ptr("global"), Sandbox: ptr("sb1")})
			},
			status: http.StatusOK, answer: map[string]any{"items": []any{server}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.McpServer); len(got) != 1 || *got[0].Name != "github" {
					t.Errorf("servers %+v", got)
				}
			},
		},
		{
			name: "ListMCPServers/nil", method: http.MethodGet, path: "/v1/mcp/servers",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.ListMCPServers(ctx, nil) },
			status: http.StatusOK, answer: map[string]any{"items": []any{}},
		},
		{
			name: "MCPServer", method: http.MethodGet, path: "/v1/mcp/servers/global/github",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.MCPServer(ctx, "global", "github") },
			status: http.StatusOK, answer: server,
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.McpServer](t, v); got.Url == nil || *got.Url != *server.Url {
					t.Errorf("server %+v", got)
				}
			},
		},
		{
			name: "PutMCPServer", method: http.MethodPut, path: "/v1/mcp/servers/sandbox:sb1/github", key: true,
			body: `{"transport":"http","url":"https://mcp.example/github","headers":{"Authorization":"secret:GITHUB_TOKEN"},"tools_deny":["delete_repo"]}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.PutMCPServer(ctx, "sandbox:sb1", "github", api.McpServerSpec{
					Transport: api.McpTransportHTTP, Url: ptr("https://mcp.example/github"),
					Headers: &map[string]string{"Authorization": "secret:GITHUB_TOKEN"}, ToolsDeny: &[]string{"delete_repo"},
				})
			},
			status: http.StatusOK, answer: server,
		},
		{
			name: "DeleteMCPServer", method: http.MethodDelete, path: "/v1/mcp/servers/global/github",
			call: func(ctx context.Context, c *Client) (any, error) {
				return nil, c.DeleteMCPServer(ctx, "global", "github")
			},
			status: http.StatusNoContent,
		},
		{
			name: "ApproveMCPServer", method: http.MethodPost, path: "/v1/mcp/servers/global/github/approve", key: true,
			call:   func(ctx context.Context, c *Client) (any, error) { return c.ApproveMCPServer(ctx, "global", "github") },
			status: http.StatusOK, answer: server,
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.McpServer](t, v); got.Approved == nil || !*got.Approved {
					t.Errorf("server %+v", got)
				}
			},
		},
		{
			name: "StartMCPLogin", method: http.MethodPost, path: "/v1/mcp/servers/global/github/login", key: true,
			body: `{"method":"manual"}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.StartMCPLogin(ctx, "global", "github", api.McpLoginRequest{Method: api.McpLoginRequestMethodManual})
			},
			status: http.StatusAccepted, answer: testOp(api.OperationKindMcpLogin),
			check: checkOp(api.OperationKindMcpLogin),
		},
		{
			name: "DeleteMCPLogin", method: http.MethodDelete, path: "/v1/mcp/servers/global/github/login",
			call: func(ctx context.Context, c *Client) (any, error) {
				return nil, c.DeleteMCPLogin(ctx, "global", "github")
			},
			status: http.StatusNoContent,
		},
		{
			name: "SandboxMCP", method: http.MethodGet, path: "/v1/sandboxes/sb1/mcp",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.SandboxMCP(ctx, "sb1", false) },
			status: http.StatusOK, answer: api.SandboxMcp{Enabled: true, GatewayUrl: "http://mcp.sandpit.internal/", Servers: []api.McpServerStatus{}},
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.SandboxMcp](t, v); !got.Enabled || got.GatewayUrl == "" {
					t.Errorf("sandbox MCP %+v", got)
				}
			},
		},
		{
			name: "SandboxMCP/tools", method: http.MethodGet, path: "/v1/sandboxes/sb1/mcp", query: "tools=true",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.SandboxMCP(ctx, "sb1", true) },
			status: http.StatusOK,
			answer: api.SandboxMcp{Enabled: true, GatewayUrl: "http://mcp.sandpit.internal/", Servers: []api.McpServerStatus{},
				Tools: &[]api.McpTool{{Name: "github_list_issues", Server: "github", Allowed: true}}},
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.SandboxMcp](t, v); got.Tools == nil || len(*got.Tools) != 1 {
					t.Errorf("sandbox MCP %+v", got)
				}
			},
		},
	})
}
