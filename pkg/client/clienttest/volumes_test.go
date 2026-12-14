package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/client"
)

func TestVolumesStub(t *testing.T) {
	expectStubs(t, "Kit support", []stubCall{
		{"ListHostMounts", func(ctx context.Context, c *client.Client) error { _, err := c.ListHostMounts(ctx, nil); return err }},
		{"RemoveHostMount", func(ctx context.Context, c *client.Client) error { return c.RemoveHostMount(ctx, "hm-1") }},
		{"ListVolumes", func(ctx context.Context, c *client.Client) error { _, err := c.ListVolumes(ctx, nil); return err }},
		{"RemoveVolume", func(ctx context.Context, c *client.Client) error { return c.RemoveVolume(ctx, "data", nil) }},
	})
}
