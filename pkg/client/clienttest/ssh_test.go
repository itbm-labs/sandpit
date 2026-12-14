package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/client"
)

func TestSSHStub(t *testing.T) {
	expectStubs(t, "The SSH endpoint", []stubCall{
		{"SandboxSSH", func(ctx context.Context, c *client.Client) error { _, err := c.SandboxSSH(ctx, "box"); return err }},
		{"DialSSH", func(ctx context.Context, c *client.Client) error { return closeErr(c.DialSSH(ctx, "box")) }},
	})
}
