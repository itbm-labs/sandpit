package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestSinksStub(t *testing.T) {
	expectStubs(t, "Event sinks", []stubCall{
		{"EventSinks", func(ctx context.Context, c *client.Client) error { _, err := c.EventSinks(ctx); return err }},
		{"PutEventSinkCredential", func(ctx context.Context, c *client.Client) error {
			return c.PutEventSinkCredential(ctx, "siem", api.EventSinkCredential{Headers: map[string]string{"Authorization": "Bearer x"}})
		}},
	})
}
