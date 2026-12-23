package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// DriverPlugins lists the backend driver plug-ins of the settings
// (drivers.plugins), with their state. A plug-in that works is also a
// backend in SystemInfo.
func (c *Client) DriverPlugins(ctx context.Context) ([]api.DriverPlugin, error) {
	resp, err := c.api.ListDriverPluginsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}
