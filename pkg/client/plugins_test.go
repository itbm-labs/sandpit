package client

import (
	"context"
	"net/http"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestPluginShapes checks the request of DriverPlugins.
func TestPluginShapes(t *testing.T) {
	runShapes(t, []shapeCase{
		{
			name: "DriverPlugins", method: http.MethodGet, path: "/v1/system/plugins",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.DriverPlugins(ctx) },
			status: http.StatusOK,
			answer: map[string]any{"items": []any{api.DriverPlugin{Name: "firecracker", Path: "/usr/libexec/sandpit/drivers/firecracker", Sha256: "abc", State: api.DriverPluginStateRunning}}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.DriverPlugin); len(got) != 1 || got[0].State != api.DriverPluginStateRunning {
					t.Errorf("plugins %+v", got)
				}
			},
		},
	})
}
