package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestMCPLoginStub(t *testing.T) {
	expectStubs(t, "The MCP gateway", []stubCall{
		{"StartMCPLogin", func(ctx context.Context, c *client.Client) error {
			_, err := c.StartMCPLogin(ctx, "global", "github", api.McpLoginRequest{Method: api.McpLoginRequestMethodManual})
			return err
		}},
		{"DeleteMCPLogin", func(ctx context.Context, c *client.Client) error { return c.DeleteMCPLogin(ctx, "global", "github") }},
	})
}
