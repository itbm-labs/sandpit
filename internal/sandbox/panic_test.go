package sandbox

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// panicDriver panics in the next call of one method.
type panicDriver struct {
	*fakeDriver
	next atomic.Pointer[string]
}

func (d *panicDriver) arm(method string) { d.next.Store(&method) }

func (d *panicDriver) check(method string) {
	if p := d.next.Load(); p != nil && *p == method && d.next.CompareAndSwap(p, nil) {
		panic("fault in " + method + "\x1b[31m")
	}
}

func (d *panicDriver) Prepare(ctx context.Context, spec *backend.Spec) error {
	d.check("prepare")
	return d.fakeDriver.Prepare(ctx, spec)
}

func (d *panicDriver) Start(ctx context.Context, spec *backend.Spec) error {
	d.check("start")
	return d.fakeDriver.Start(ctx, spec)
}

func (d *panicDriver) Stop(ctx context.Context, id string, timeout time.Duration) error {
	d.check("stop")
	return d.fakeDriver.Stop(ctx, id, timeout)
}

func (d *panicDriver) Remove(ctx context.Context, id string) error {
	d.check("remove")
	return d.fakeDriver.Remove(ctx, id)
}

// A panic in an operation fails the operation. The daemon, the other
// sandboxes and the next operation of the same sandbox work.
func TestOperationPanic(t *testing.T) {
	pd := &panicDriver{}
	te := newTestEnv(t, withKitGrants, func(te *testEnv, o *Options) {
		pd.fakeDriver = te.drv
		o.Drivers = map[string]backend.Driver{"gvisor": pd}
	})
	other := te.create(CreateRequest{Agent: "shell", Name: "other", Start: true})
	ws := workspaceDir(t, "app")
	req := CreateRequest{Agent: "claude", Workspace: ws}
	fails := func(method string, want Repair, op func() (*Operation, error)) *Sandbox {
		t.Helper()
		pd.arm(method)
		o, err := op()
		if err != nil {
			t.Fatal(err)
		}
		if o = te.wait(o); o.State != OpFailed || o.Err.Code != CodeInternal || o.Err.Hint == "" {
			t.Fatalf("operation with a panic in %s: %s %+v", method, o.State, o.Err)
		}
		if o.Sandbox == nil || o.Sandbox.State != StateError || o.Sandbox.Repair != want || o.Sandbox.Error == "" {
			t.Fatalf("sandbox after a panic in %s: %+v", method, o.Sandbox)
		}
		if got := te.get(other.ID); got.State != StateRunning {
			t.Fatalf("the other sandbox is %s", got.State)
		}
		return o.Sandbox
	}

	sb := fails("prepare", RepairCreate, func() (*Operation, error) { return te.m.Create(bg, req) })
	if got := te.create(req); got.ID != sb.ID || got.State != StateStopped {
		t.Fatalf("the next create: %s %s", got.ID, got.State)
	}
	fails("start", "", func() (*Operation, error) { return te.m.Start(bg, sb.ID) })
	te.mustOp(te.m.Start(bg, sb.ID))
	fails("stop", "", func() (*Operation, error) { return te.m.Stop(bg, sb.ID, 0) })
	te.mustOp(te.m.Start(bg, sb.ID))
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("after the next start: %s", got.State)
	}
	fails("remove", RepairRemove, func() (*Operation, error) { return te.m.Remove(bg, sb.ID, true) })
	te.mustOp(te.m.Remove(bg, sb.ID, false))

	kit := te.create(CreateRequest{Agent: "shell", Name: "kitty", Kits: []kits.RefArgs{{Ref: hookKit(te)}}})
	fails("prepare", RepairRecreate, func() (*Operation, error) { return te.m.Recreate(bg, kit.ID, RecreateRequest{}) })
	te.mustOp(te.m.Recreate(bg, kit.ID, RecreateRequest{}))
}

// importOnce exports the sandbox name of src, imports it into dst and
// returns the ended operation.
func importOnce(t *testing.T, src, dst *testEnv, name string) *Operation {
	t.Helper()
	man, err := src.m.ExportManifest(bg, name)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := dst.m.CheckImport(bg, man, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := src.m.Export(bg, name, ExportOptions{Disk: plan.DiskFormat, NoTemplate: !plan.NeedsTemplate}, &buf); err != nil {
		t.Fatal(err)
	}
	op, err := dst.m.Import(bg, &buf, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return dst.wait(op)
}

// A panic in an import gives the operation lock free.
func TestImportPanic(t *testing.T) {
	src, _ := newMoveSource(t)
	pd := &panicDriver{}
	dst := newMoveTarget(t, func(te *testEnv, o *Options) {
		pd.fakeDriver = te.drv
		o.Drivers = map[string]backend.Driver{"gvisor": pd}
	})
	src.create(CreateRequest{Agent: "shell", Name: "web"})
	pd.arm("prepare")
	o := importOnce(t, src, dst, "web")
	if o.State != OpFailed {
		t.Fatal("the import succeeded")
	}
	if got := dst.get("web"); got.State != StateError || got.Repair != RepairRemove {
		t.Fatalf("after the import: %s %q", got.State, got.Repair)
	}
	dst.mustOp(dst.m.Remove(bg, "web", false))
	if o := importOnce(t, src, dst, "web"); o.State != OpSucceeded {
		t.Fatalf("the next import: %+v", o.Err)
	}
}

// After a panic with a lock of the manager, the daemon cannot go on: the
// next request would wait without end.
func TestLocksFree(t *testing.T) {
	te := newTestEnv(t)
	if !te.mi.locksFree(time.Second) {
		t.Error("the locks of an idle manager are not free")
	}
	for _, mu := range []interface {
		Lock()
		Unlock()
	}{&te.mi.mu, &te.mi.opMu} {
		mu.Lock()
		if te.mi.locksFree(10 * time.Millisecond) {
			t.Error("a held lock is free")
		}
		mu.Unlock()
	}
}
