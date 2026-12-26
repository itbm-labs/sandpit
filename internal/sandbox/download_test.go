package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// A user can cancel a template pull that waits for the registry.
func TestCancelRegistryPull(t *testing.T) {
	te := newTestEnv(t)
	ref := stallServer(t) + "/stall/img:1"
	op := te.started(te.m.PullTemplate(bg, ref))
	eventually(t, "the pull", func() bool {
		o, _ := te.m.Operation(op.ID)
		return o != nil && strings.Contains(o.Progress, "pull")
	})
	start := time.Now()
	if _, err := te.m.CancelOperation(op.ID); err != nil {
		t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil || o.Err.Code != CodeConflict || o.Err.Message != "the operation was cancelled" {
		t.Fatalf("the cancelled pull %+v, error %+v", o, o.Err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the cancel took %s", d)
	}
	if n := len(te.m.Templates()); n != 0 {
		t.Errorf("%d templates after the cancel", n)
	}
}

// An operation shows its download while it runs, but the operation events
// do not tell about it.
func TestOperationDownload(t *testing.T) {
	te := newTestEnv(t)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeOperation}})
	defer cancel()
	step, set := make(chan struct{}), make(chan struct{})
	var late func(done, total int64)
	op := te.started(te.mi.runOp(OpTemplatePull, "img", "", func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		f := te.mi.downloadBytes(ctx)
		late = f
		for _, b := range [][2]int64{{0, 100}, {40, 100}, {0, 0}, {60, 100}} {
			f(b[0], b[1])
			set <- struct{}{}
			<-step
		}
		return nil, nil, nil
	}))
	for _, want := range []*Download{{0, 100}, {40, 100}, nil, {60, 100}} {
		<-set
		o, err := te.m.Operation(op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if (o.Download == nil) != (want == nil) || want != nil && *o.Download != *want {
			t.Errorf("download %+v, want %+v", o.Download, want)
		}
		step <- struct{}{}
	}
	if o := te.wait(op); o.State != OpSucceeded || o.Download != nil {
		t.Errorf("the ended operation %+v", o)
	}
	// Bytes that come after the end change nothing.
	late(100, 100)
	if o, err := te.m.Operation(op.ID); err != nil || o.Download != nil {
		t.Errorf("the ended operation %+v, %v", o, err)
	}
	// The events: pending, running and succeeded. The last one comes after the
	// list of the operations has the end.
	eventually(t, "the events of the operation", func() bool { return len(ch) >= 3 })
	if n := len(waittest.Drain(ch, 100*time.Millisecond)); n != 3 {
		t.Errorf("%d operation events, want 3", n)
	}

	// Work that is not of an operation has no download to set.
	if te.mi.downloadBytes(bg) != nil {
		t.Error("a function for a context with no operation")
	}
}
