package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestHelpersStub(t *testing.T) {
	expectStubs(t, "Credential helpers", []stubCall{
		{"SetSecretHelper", func(ctx context.Context, c *client.Client) error {
			_, err := c.SetSecretHelper(ctx, "global", "anthropic", api.SecretHelperRef{Helper: "vault", Key: "kv/anthropic"})
			return err
		}},
		{"SecretHelpers", func(ctx context.Context, c *client.Client) error { _, err := c.SecretHelpers(ctx); return err }},
		{"SecretHelperKeys", func(ctx context.Context, c *client.Client) error {
			_, err := c.SecretHelperKeys(ctx, "vault")
			return err
		}},
	})
}
