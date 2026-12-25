package clienttest

import (
	"context"
	"io"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestBuilderFake checks that the fake gives a kept builder to the next
// build, and that a lost builder goes.
func TestBuilderFake(t *testing.T) {
	c, s := newStubClient(t)
	ctx := context.Background()
	const lease = "00112233445566778899aabbccddeeff"
	create := func() *api.Operation {
		t.Helper()
		op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell", Template: ptr("docker:29"),
			Builder: &api.BuilderCreate{Cache: ptr("docker"), LeaseId: lease, LeaseSeconds: 60}})
		if err != nil {
			t.Fatal(err)
		}
		// A failed operation comes with its error.
		if op, err = c.Wait(ctx, op.Id); op == nil {
			t.Fatal(err)
		}
		return op
	}
	first := create()
	id := *first.Target
	if err := c.RenewLease(ctx, id, lease); err != nil || s.LeaseRenewals() != 1 {
		t.Errorf("renew: %v, %d renewals", err, s.LeaseRenewals())
	}
	if err := c.RenewLease(ctx, id, "another"); !client.IsConflict(err) {
		t.Errorf("another lease: %v", err)
	}
	if _, err := c.ReleaseBuilder(ctx, id, lease, false); err != nil {
		t.Fatal(err)
	}
	if err := c.RenewLease(ctx, id, lease); !client.IsConflict(err) {
		t.Errorf("a renewal after the release: %v", err)
	}
	if op := create(); *op.Target != id {
		t.Errorf("the second build got %s, want the kept builder %s", *op.Target, id)
	}
	if got, err := c.ClearBuildCache(ctx); err != nil || got.Removed != 0 || got.InUse != 1 {
		t.Errorf("clear in a build: %+v, %v", got, err)
	}
	if _, err := c.ReleaseBuilder(ctx, id, lease, false); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.LoseBuilder = true
	s.mu.Unlock()
	op := create()
	if op.State != api.OperationStateFailed || op.Error == nil || *op.Error.Reason != "builder_lost" {
		t.Errorf("lost builder: %+v", op)
	}
	if op := create(); op.State != api.OperationStateSucceeded || *op.Target == id {
		t.Errorf("after the lost builder: %+v", op)
	}
}

// TestShareTemplateFake checks the export and the push of a template.
func TestShareTemplateFake(t *testing.T) {
	c, s := newStubClient(t)
	ctx := context.Background()
	s.mu.Lock()
	s.Templates = []api.Template{{Id: "aabbccddeeff", Ref: "team/dev:1"}}
	s.mu.Unlock()
	rc, err := c.ExportTemplate(ctx, "team/dev:1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(b) != "archive of aabbccddeeff" {
		t.Errorf("export %q, %v", b, err)
	}
	if _, err := c.ExportTemplate(ctx, "nothing:1"); !client.IsNotFound(err) {
		t.Errorf("no template: %v", err)
	}
	if _, err := c.PushTemplate(ctx, "team/dev:1", "ghcr.io/acme/dev:1"); err != nil {
		t.Fatal(err)
	}
	if p := s.Pushes(); len(p) != 1 || p[0] != (Push{"team/dev:1", "ghcr.io/acme/dev:1"}) {
		t.Errorf("pushes %+v", p)
	}
}
