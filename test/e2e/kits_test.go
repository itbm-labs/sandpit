//go:build e2e

package e2e

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

// kitTestTimeout is the time of a kit test: each create composes the kits
// and writes the image of the kits to the template store.
const kitTestTimeout = 15 * time.Minute

// createKitSandbox makes a sandbox of the shell agent with the kits refs
// through the SDK, and waits for the operation. An empty ws makes a
// mountless sandbox. The cleanup removes the sandbox.
func createKitSandbox(ctx context.Context, t *testing.T, d *Daemon, name, ws string, start bool, refs ...api.KitRefArgs) error {
	t.Helper()
	req := api.SandboxCreate{Agent: "shell", Name: &name, Kits: &refs, Start: &start}
	if ws != "" {
		req.Workspace = &ws
	} else {
		mode := api.WorkspaceMode("mountless")
		req.Mode = &mode
	}
	op, err := d.Client().CreateSandbox(ctx, req)
	if err != nil {
		return err
	}
	d.CleanupSandbox(t, name)
	_, err = d.Client().Wait(ctx, op.Id)
	return err
}

// wantClientErr checks that err is a *client.Error with the code and the
// reason.
func wantClientErr(t *testing.T, err error, code, reason string) *client.Error {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v (%T), want a *client.Error", err, err)
	}
	if e.Code != code || e.Reason != reason {
		t.Fatalf("error = %s %q (%s), want %s %q", e.Code, e.Reason, e.Message, code, reason)
	}
	return e
}

// sandboxKit returns the kit state of the sandbox name.
func sandboxKit(ctx context.Context, t *testing.T, d *Daemon, name string) *api.SandboxKit {
	t.Helper()
	k, err := d.Client().SandboxKit(ctx, name)
	if err != nil {
		t.Fatalf("SandboxKit %s: %v", name, err)
	}
	return k
}

// recreate recreates the sandbox name and waits for the operation.
func recreate(ctx context.Context, t *testing.T, d *Daemon, name string, req api.SandboxRecreate) {
	t.Helper()
	op, err := d.Client().RecreateSandbox(ctx, name, req)
	if err != nil {
		t.Fatalf("recreate %s: %v", name, err)
	}
	if op.Kind != api.OperationKindSandboxRecreate {
		t.Errorf("the operation has the kind %s", op.Kind)
	}
	if _, err := d.Client().Wait(ctx, op.Id); err != nil {
		t.Fatalf("recreate %s: %v", name, err)
	}
}

// TestKitCreate makes a sandbox from a workload kit, and checks a
// restart, a recreate and the capability types that no handler claims.
func TestKitCreate(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	ref, _ := newE2EKit(t, d, e2eKit{})
	ws := NewWorkspace(t)
	name := UniqueName("kit")

	if err := createKitSandbox(ctx, t, d, name, ws, true, api.KitRefArgs{Ref: ref}); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	sb := d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if sb.Kit == nil || !slices.Equal(sb.Kit.Refs, []string{ref}) || sb.Kit.Phase == nil || *sb.Kit.Phase != api.KitPhaseRuntime {
		t.Fatalf("kit summary %+v", sb.Kit)
	}
	kit := sandboxKit(ctx, t, d, name)
	if kit.Lock == "" || len(kit.Refs) != 1 || kit.Refs[0].Ref != ref || kit.Phase == nil || *kit.Phase != api.KitPhaseRuntime {
		t.Fatalf("kit state %+v", kit)
	}
	lock := kit.Lock

	// The image of the kit is the root file system of the sandbox.
	d.Sh(t, name, "test -f /etc/os-release")
	gws := GuestPath(t, ws)
	// /var/tmp is on the root disk, and the agent user can write to it
	// also when it is not root (a rootless daemon).
	d.Sh(t, name, "echo root > /var/tmp/kit-root-marker && echo ws > "+gws+"/kit-ws-file")

	// A restart keeps the root disk and the lock.
	d.MustRun(t, "stop", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	d.Sh(t, name, "test -f /var/tmp/kit-root-marker")
	if k := sandboxKit(ctx, t, d, name); k.Lock != lock {
		t.Errorf("the restart changed the lock:\n%s\nwant\n%s", k.Lock, lock)
	}

	// A recreate makes the root disk again from the kits. The sandbox
	// keeps its ID and its workspace, and runs again.
	recreate(ctx, t, d, name, api.SandboxRecreate{})
	sb2 := d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if sb2.Id != sb.Id {
		t.Errorf("the recreate gave a new ID %s, want %s", sb2.Id, sb.Id)
	}
	if r := d.Exec(t, name, "test", "-e", "/var/tmp/kit-root-marker"); r.Code == 0 {
		t.Error("the change to the root disk is still there after the recreate")
	}
	if got := readFile(t, filepath.Join(ws, "kit-ws-file")); got != "ws\n" {
		t.Errorf("the workspace file after the recreate: %q", got)
	}
	if out := d.Sh(t, name, "cat "+gws+"/kit-ws-file"); out != "ws\n" {
		t.Errorf("the workspace file in the sandbox after the recreate: %q", out)
	}
	if k := sandboxKit(ctx, t, d, name); k.Lock != lock {
		t.Errorf("the recreate of the same kit changed the lock")
	}

	// A required capability type that no handler claims stops the
	// create; an optional one is skipped and recorded.
	required, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{e2eCap(t, "display@1", false)}})
	err := createKitSandbox(ctx, t, d, UniqueName("kitreq"), "", false, api.KitRefArgs{Ref: required})
	e := wantClientErr(t, err, client.CodeInvalid, client.ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "display@1") {
		t.Errorf("message %q", e.Message)
	}
	optional, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{e2eCap(t, "display@1", true)}})
	optName := UniqueName("kitopt")
	if err := createKitSandbox(ctx, t, d, optName, "", true, api.KitRefArgs{Ref: optional}); err != nil {
		t.Fatalf("create with an optional type: %v", err)
	}
	d.WaitState(t, optName, api.SandboxStateRunning, stateTimeout)
	k := sandboxKit(ctx, t, d, optName)
	if k.Selection == nil || k.Selection.Skipped == nil || len(*k.Selection.Skipped) != 1 {
		t.Errorf("selection %+v", k.Selection)
	}

	// A sandbox with no kits has no kit state.
	plain := d.CreateShell(t, "")
	_, err = d.Client().SandboxKit(ctx, plain.Name)
	wantClientErr(t, err, client.CodeNotFound, "")
}

// TestKitWidening recreates a kit sandbox after the tag of its kit moved
// to a new version. The new version asks for no new permission, so the
// recreate needs no grant and no approval, and the lock gets the new
// digest.
func TestKitWidening(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	ref, dir := newE2EKit(t, d, e2eKit{version: "1.0.0"})
	name := UniqueName("kitw")
	if err := createKitSandbox(ctx, t, d, name, "", false, api.KitRefArgs{Ref: ref}); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	lock := sandboxKit(ctx, t, d, name).Lock

	writeE2EKit(t, d, dir, "1.0", e2eKit{version: "1.1.0"})
	ins, err := d.Client().InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: ref}}})
	if err != nil {
		t.Fatalf("InspectKit: %v", err)
	}
	if len(ins.Widenings) != 0 {
		t.Errorf("widenings %+v", ins.Widenings)
	}
	recreate(ctx, t, d, name, api.SandboxRecreate{})
	sb := d.Inspect(t, name)
	if sb.State != api.SandboxStateStopped {
		t.Errorf("the recreate of a stopped sandbox left it %s", sb.State)
	}
	if k := sandboxKit(ctx, t, d, name); k.Lock == lock {
		t.Error("the lock did not change after the tag moved")
	}
	d.MustRun(t, "start", name)
	sb = d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if sb.Kit == nil || sb.Kit.Phase == nil || *sb.Kit.Phase != api.KitPhaseRuntime {
		t.Errorf("kit summary after the start %+v", sb.Kit)
	}

	t.Run("widening", func(t *testing.T) {
		t.Skip("this daemon claims no capability type of the Kit Specification, so no kit can widen the permission surface yet")
	})
}

// TestKitApproval checks the grants and the approvals of kits with
// approvals on. The kit asks only for a type that no handler claims, so
// its surface is empty: the create asks nothing.
func TestKitApproval(t *testing.T) {
	d := NewDaemon(t, WithSettings(map[string]any{"approvals": map[string]any{"enabled": true, "timeout": "90s"}}))
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	ref, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{e2eCap(t, "sbx@1", true)}})

	ins, err := c.InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: ref}}})
	if err != nil {
		t.Fatalf("InspectKit: %v", err)
	}
	if len(ins.Widenings) != 0 || len(ins.Capabilities) != 1 || ins.Capabilities[0].Claimed {
		t.Errorf("inspection %+v", ins)
	}
	g, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: ref}}})
	if err != nil || g.Id == "" {
		t.Fatalf("PutKitGrant: %+v, %v", g, err)
	}

	name := UniqueName("kita")
	if err := createKitSandbox(ctx, t, d, name, "", true, api.KitRefArgs{Ref: ref}); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	list, err := c.ListApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Kind != nil && *a.Kind == api.ApprovalKindKit {
			t.Errorf("a kit approval waits: %+v", a)
		}
	}
	// A recreate with the same kits asks nothing either.
	recreate(ctx, t, d, name, api.SandboxRecreate{RejectCapabilities: &[]string{"sbx@1"}})
	if k := sandboxKit(ctx, t, d, name); k.Selection == nil {
		t.Errorf("kit state after the recreate %+v", k)
	}

	t.Run("asked", func(t *testing.T) {
		t.Skip("this daemon claims no capability type of the Kit Specification, so no kit asks for a permission that needs an approval yet")
	})
}
