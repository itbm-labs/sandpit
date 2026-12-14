package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestMCPStub(t *testing.T) {
	expectStubs(t, "The MCP gateway", []stubCall{
		{"ListMCPServers", func(ctx context.Context, c *client.Client) error { _, err := c.ListMCPServers(ctx, nil); return err }},
		{"MCPServer", func(ctx context.Context, c *client.Client) error {
			_, err := c.MCPServer(ctx, "global", "github")
			return err
		}},
		{"PutMCPServer", func(ctx context.Context, c *client.Client) error {
			_, err := c.PutMCPServer(ctx, "global", "github", api.McpServerSpec{Transport: api.McpTransportHTTP})
			return err
		}},
		{"DeleteMCPServer", func(ctx context.Context, c *client.Client) error { return c.DeleteMCPServer(ctx, "global", "github") }},
		{"ApproveMCPServer", func(ctx context.Context, c *client.Client) error {
			_, err := c.ApproveMCPServer(ctx, "global", "github")
			return err
		}},
		{"SandboxMCP", func(ctx context.Context, c *client.Client) error {
			_, err := c.SandboxMCP(ctx, "box", true)
			return err
		}},
	})
}

// TestMCPSettingsStub checks the updateSettingsMCP hook: as in the daemon,
// a settings change of mcp_gateway answers 501 and changes nothing.
func TestMCPSettingsStub(t *testing.T) {
	c, _ := newStubClient(t)
	ctx := context.Background()
	before, err := c.DaemonSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backend := "microvm"
	if before.Backend == backend {
		backend = "gvisor"
	}
	off := false
	_, err = c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{McpGateway: &off, Backend: &backend})
	expectStubError(t, "The MCP gateway", err)
	if after, err := c.DaemonSettings(ctx); err != nil || after.Backend != before.Backend {
		t.Errorf("a refused change changed the settings: %+v, %v", after, err)
	}
}
