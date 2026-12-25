package clienttest

import (
	"context"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// A template pull shows its download while it runs, and it can be
// cancelled.
func TestTemplatePullDownloadAndCancel(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.OpPolls = 4

	op, err := c.PullTemplate(ctx, "alpine:3.22")
	if err != nil {
		t.Fatal(err)
	}
	last := int64(-1)
	for range 4 {
		o, err := c.GetOperation(ctx, op.Id)
		if err != nil {
			t.Fatal(err)
		}
		if o.Download == nil || o.Download.DoneBytes <= last || o.Download.DoneBytes > o.Download.TotalBytes {
			t.Fatalf("download %+v after %d bytes", o.Download, last)
		}
		last = o.Download.DoneBytes
	}
	if o, err := c.GetOperation(ctx, op.Id); err != nil || o.State != api.OperationStateSucceeded || o.Download != nil {
		t.Fatalf("the ended operation %+v, %v", o, err)
	}

	op, err = c.PullTemplate(ctx, "alpine:3.21")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelOperation(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	o, err := c.GetOperation(ctx, op.Id)
	if err != nil || o.State != api.OperationStateFailed || o.Error == nil || o.Error.Code != client.CodeConflict {
		t.Fatalf("the cancelled operation %+v, %v", o, err)
	}
	if list, err := c.ListTemplates(ctx); err != nil || len(list) != 1 {
		t.Errorf("templates %v, %v, want one", list, err)
	}

	// A daemon of an old version tells nothing about the bytes.
	srv.NoDownload = true
	op, err = c.PullTemplate(ctx, "alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	if o, err := c.GetOperation(ctx, op.Id); err != nil || o.Download != nil {
		t.Errorf("operation %+v, %v", o, err)
	}
}
