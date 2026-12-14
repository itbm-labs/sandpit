package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestRemoteStub(t *testing.T) {
	expectStubs(t, "Remote host access", []stubCall{
		{"RemoteAccess", func(ctx context.Context, c *client.Client) error { _, err := c.RemoteAccess(ctx); return err }},
		{"CreateTLSClient", func(ctx context.Context, c *client.Client) error {
			_, err := c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeAdmin})
			return err
		}},
	})
}
