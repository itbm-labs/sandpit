package clienttest

import (
	"context"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestDriverPlugins(t *testing.T) {
	c, s := newStubClient(t)
	ctx := context.Background()
	items, err := c.DriverPlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Errorf("items = %+v, want none", items)
	}
	caps := []string{"change_export", "review_read"}
	want := []api.DriverPlugin{
		{Name: "gvplug", Path: "/opt/gvplug", Sha256: strings.Repeat("a", 64), State: api.DriverPluginStateRunning, Kind: ptr("container"), Capabilities: &caps},
		{Name: "broken", Path: "/opt/broken", Sha256: strings.Repeat("b", 64), State: api.DriverPluginStateFailed, Error: ptr("the plug-in did not start")},
	}
	s.SetDriverPlugins(want)
	// A change of the slice of the test does not change the fake.
	caps[0] = "changed"
	items, err = c.DriverPlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Name != "gvplug" || items[1].State != api.DriverPluginStateFailed {
		t.Fatalf("items = %+v", items)
	}
	if got := *items[0].Capabilities; got[0] != "change_export" {
		t.Errorf("capabilities = %q", got)
	}
	if items[1].Error == nil || *items[1].Error != "the plug-in did not start" {
		t.Errorf("error = %v", items[1].Error)
	}
	s.SetDriverPlugins(nil)
	if items, err = c.DriverPlugins(ctx); err != nil || len(items) != 0 {
		t.Errorf("after a reset: %+v, %v", items, err)
	}
}
