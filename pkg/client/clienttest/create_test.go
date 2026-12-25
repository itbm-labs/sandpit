package clienttest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

func TestStrictCreate(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.StrictCreate = true
	srv.Info.Features = nil
	folder := t.TempDir()
	req := api.SandboxCreate{Agent: "claude", Workspace: &folder}

	// A daemon of an earlier version does not make official templates.
	_, err := c.CreateSandbox(ctx, req)
	wantKitLibErr(t, err, 404, client.CodeNotFound, "")
	if n := len(srv.Sandboxes); n != 0 {
		t.Fatalf("%d sandboxes after a create that failed", n)
	}
	ref, err := officialtemplates.RefFor("claude-code", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	srv.Lock()
	srv.Templates = append(srv.Templates, api.Template{Id: "1", Ref: ref})
	srv.Unlock()
	op, err := c.CreateSandbox(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if o, err := c.GetOperation(ctx, op.Id); err != nil || o.Download != nil {
		t.Errorf("operation %+v, %v; want no download", o, err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}

	// The same agent, folder and mode give the same sandbox, also with no
	// template.
	srv.Lock()
	srv.Templates = nil
	srv.Unlock()
	again, err := c.CreateSandbox(ctx, req)
	if err != nil || *again.Target != *op.Target {
		t.Fatalf("the second create = %+v, %v; want the sandbox %s", again, err, *op.Target)
	}
	if op.Reused == nil || *op.Reused || again.Reused == nil || !*again.Reused {
		t.Errorf("reused %v and %v, want false and true", op.Reused, again.Reused)
	}
	// The cancel of a create that uses this sandbox does not remove it.
	if _, err := c.CancelOperation(ctx, again.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetSandbox(ctx, *op.Target); err != nil {
		t.Errorf("the sandbox after the cancel of its second create: %v", err)
	}
	// A sandbox whose create did not end needs the template, and the create
	// makes it again.
	srv.Lock()
	half := api.SandboxRepairCreate
	srv.Sandboxes[*op.Target].Repair, srv.Sandboxes[*op.Target].State = &half, api.SandboxStateError
	srv.Unlock()
	_, err = c.CreateSandbox(ctx, req)
	wantKitLibErr(t, err, 404, client.CodeNotFound, "")
	srv.Lock()
	srv.Templates = []api.Template{{Id: "1", Ref: ref}}
	srv.Unlock()
	fixed, err := c.CreateSandbox(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, fixed.Id); err != nil {
		t.Fatal(err)
	}
	if *fixed.Target != *op.Target || fixed.Reused == nil || *fixed.Reused {
		t.Errorf("the create of a sandbox that is not complete: %+v; want the sandbox %s, not reused", fixed, *op.Target)
	}
	if sb, err := c.GetSandbox(ctx, *op.Target); err != nil || sb.Repair != nil || sb.State != api.SandboxStateRunning {
		t.Errorf("the sandbox after that create: %+v, %v", sb, err)
	}
	srv.Lock()
	srv.Templates = nil
	srv.Unlock()

	other := t.TempDir()
	name := "claude-sandbox-2"
	srv.Lock()
	for _, sb := range srv.Sandboxes {
		name = sb.Name
	}
	srv.Unlock()
	_, err = c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &other, Name: &name})
	wantKitLibErr(t, err, 409, client.CodeConflict, "")

	// The shell uses the base image, which the create downloads.
	srv.OpPolls = 3
	op, err = c.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell", Workspace: &folder})
	if err != nil {
		t.Fatal(err)
	}
	if o, err := c.GetOperation(ctx, op.Id); err != nil || o.Download == nil {
		t.Errorf("operation %+v, %v; want a download", o, err)
	}
	// A forced remove stops the create.
	if _, err := c.RemoveSandbox(ctx, *op.Target, true); err != nil {
		t.Fatal(err)
	}
	if o, err := c.GetOperation(ctx, op.Id); err != nil || o.State != api.OperationStateFailed || o.Error == nil {
		t.Errorf("operation %+v, %v; want a failed create", o, err)
	}
	if len(srv.Templates) != 0 {
		t.Errorf("templates %+v after a create that stopped", srv.Templates)
	}
}

// The create makes the official agent template that the host does not have:
// first the download of the base image, then the layer of the agent.
func TestStrictCreateOfficial(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.StrictCreate = true
	srv.OpPolls = 3
	base := officialtemplates.DefaultBaseImage()
	for _, tc := range []struct {
		name  string
		have  []api.Template
		loads int
	}{
		{"no base image", nil, 2},
		{"base image", []api.Template{{Id: "1", Ref: base}}, 0},
	} {
		srv.Lock()
		srv.Templates = tc.have
		srv.Unlock()
		folder := t.TempDir()
		op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &folder})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			o, err := c.GetOperation(ctx, op.Id)
			if err != nil || o.Progress == nil || (o.Download != nil) != (i < tc.loads) {
				t.Fatalf("%s: poll %d gives %+v, %v", tc.name, i, o, err)
			}
			if i == tc.loads-1 && o.Download.DoneBytes != o.Download.TotalBytes {
				t.Errorf("%s: the last download %+v", tc.name, o.Download)
			}
			if i >= tc.loads && !strings.Contains(*o.Progress, "claude-code") {
				t.Errorf("%s: progress %q", tc.name, *o.Progress)
			}
		}
		if _, err := c.Wait(ctx, op.Id); err != nil {
			t.Fatal(err)
		}
		ref, err := officialtemplates.RefFor("claude-code", base)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(srv.Templates); n != len(tc.have)+1 || srv.Templates[n-1].Ref != ref {
			t.Errorf("%s: templates %+v", tc.name, srv.Templates)
		}
	}
	// The name of another Sandpit version: the daemon cannot make it.
	folder, old := t.TempDir(), "sandpit.invalid/claude-code:0123456789ab"
	_, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &folder, Template: &old})
	wantKitLibErr(t, err, 404, client.CodeNotFound, "")
}
