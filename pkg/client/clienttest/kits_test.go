package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestKitsStub(t *testing.T) {
	expectStubs(t, "Kit support", []stubCall{
		{"ListKits", func(ctx context.Context, c *client.Client) error { _, err := c.ListKits(ctx); return err }},
		{"PullKit", func(ctx context.Context, c *client.Client) error {
			_, err := c.PullKit(ctx, "docker.io/acme/kit:1")
			return err
		}},
		{"InspectKit", func(ctx context.Context, c *client.Client) error {
			_, err := c.InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/kit:1"}}})
			return err
		}},
		{"RemoveKit", func(ctx context.Context, c *client.Client) error { return c.RemoveKit(ctx, "sha256:0123") }},
	})
}
