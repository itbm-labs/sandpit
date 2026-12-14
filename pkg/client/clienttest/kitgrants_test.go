package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestKitGrantsStub(t *testing.T) {
	expectStubs(t, "Kit support", []stubCall{
		{"ListKitGrants", func(ctx context.Context, c *client.Client) error { _, err := c.ListKitGrants(ctx); return err }},
		{"PutKitGrant", func(ctx context.Context, c *client.Client) error {
			_, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/kit:1"}}})
			return err
		}},
		{"DeleteKitGrant", func(ctx context.Context, c *client.Client) error { return c.DeleteKitGrant(ctx, "g-1") }},
	})
}
