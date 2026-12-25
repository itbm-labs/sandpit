package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// ListPackageCaches lists the package caches that sandboxes share, sorted by
// project and name. The daemon finds the size of each cache, so the call can
// take some seconds.
func (c *Client) ListPackageCaches(ctx context.Context) ([]api.PackageCache, error) {
	resp, err := c.api.ListPackageCachesWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// RemovePackageCache removes a package cache and its files. id is the field
// Id of the cache. A cache that a running sandbox uses gives a conflict.
func (c *Client) RemovePackageCache(ctx context.Context, id string) error {
	resp, err := c.api.RemovePackageCacheWithResponse(ctx, id)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}
