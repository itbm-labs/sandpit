package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/client"
)

func TestOrgStub(t *testing.T) {
	expectStubs(t, "Organisation policy", []stubCall{
		{"OrgPolicy", func(ctx context.Context, c *client.Client) error { _, err := c.OrgPolicy(ctx); return err }},
		{"ReloadOrgPolicy", func(ctx context.Context, c *client.Client) error { _, err := c.ReloadOrgPolicy(ctx); return err }},
	})
}
