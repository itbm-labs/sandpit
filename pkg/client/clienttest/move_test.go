package clienttest

import (
	"context"
	"strings"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestMoveStub(t *testing.T) {
	expectStubs(t, "Moving a sandbox", []stubCall{
		{"ExportManifest", func(ctx context.Context, c *client.Client) error { _, err := c.ExportManifest(ctx, "box"); return err }},
		{"ExportSandbox", func(ctx context.Context, c *client.Client) error {
			return closeErr(c.ExportSandbox(ctx, "box", client.ExportOptions{}))
		}},
		{"CheckImport", func(ctx context.Context, c *client.Client) error {
			_, err := c.CheckImport(ctx, api.SandboxImportCheck{})
			return err
		}},
		{"ImportSandbox", func(ctx context.Context, c *client.Client) error {
			_, err := c.ImportSandbox(ctx, strings.NewReader("not a tar stream"), client.ImportOptions{})
			return err
		}},
	})
}
