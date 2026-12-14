package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestTokensStub(t *testing.T) {
	expectStubs(t, "Remote host access", []stubCall{
		{"ListTokens", func(ctx context.Context, c *client.Client) error { _, err := c.ListTokens(ctx); return err }},
		{"CreateToken", func(ctx context.Context, c *client.Client) error {
			_, err := c.CreateToken(ctx, api.TokenCreate{Name: "ci", Scope: api.TokenScopeRun})
			return err
		}},
		{"DeleteToken", func(ctx context.Context, c *client.Client) error { return c.DeleteToken(ctx, "ci") }},
	})
}
