package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestSandboxKitStub(t *testing.T) {
	expectStubs(t, "Kit support", []stubCall{
		{"SandboxKit", func(ctx context.Context, c *client.Client) error { _, err := c.SandboxKit(ctx, "box"); return err }},
		{"RecreateSandbox", func(ctx context.Context, c *client.Client) error {
			_, err := c.RecreateSandbox(ctx, "box", api.SandboxRecreate{})
			return err
		}},
	})
}

// TestCreateWithKitsStub checks the createKitOptions hook: as in the
// daemon, a create request with kits answers 501 and adds no sandbox. An
// empty kit list is not a request with kits.
func TestCreateWithKitsStub(t *testing.T) {
	c, _ := newStubClient(t)
	ctx := context.Background()
	_, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "codex", Kits: &[]api.KitRefArgs{{Ref: "docker.io/acme/kit:1"}}})
	expectStubError(t, "Kit support", err)
	if list, err := c.ListSandboxes(ctx, nil); err != nil || len(list) != 0 {
		t.Errorf("a refused create added a sandbox: %v, %v", list, err)
	}
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "codex", Kits: &[]api.KitRefArgs{}})
	if err != nil {
		t.Fatalf("create with an empty kit list: %v", err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
}
