package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/client"
)

func TestPluginsStub(t *testing.T) {
	expectStubs(t, "Driver plug-ins", []stubCall{
		{"DriverPlugins", func(ctx context.Context, c *client.Client) error { _, err := c.DriverPlugins(ctx); return err }},
	})
}
