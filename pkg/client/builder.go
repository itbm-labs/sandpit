package client

import (
	"context"
	"io"
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls for the builder sandboxes with their build cache,
// and the calls that give a template to another host.

// RenewLease starts the lease time of a builder sandbox again. Call it at
// least three times in each lease time. An *Error with the code conflict
// tells that the lease ended: the daemon then ends the build.
func (c *Client) RenewLease(ctx context.Context, id, lease string) error {
	resp, err := c.api.RenewLeaseWithResponse(ctx, id, api.RenewLeaseJSONRequestBody{LeaseId: lease})
	if err != nil {
		return c.transportErr(err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return responseError(resp.HTTPResponse, resp.Body)
	}
	return nil
}

// ReleaseBuilder ends the lease of a builder sandbox at the end of a build.
// A builder with a build cache stops, and the next build gets it. Another
// builder goes. With keep, the builder becomes an ordinary sandbox. You do
// not have to wait for the operation.
func (c *Client) ReleaseBuilder(ctx context.Context, id, lease string, keep bool) (*api.Operation, error) {
	resp, err := c.api.ReleaseBuilderWithResponse(ctx, id, api.ReleaseBuilderJSONRequestBody{LeaseId: lease, Keep: &keep})
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
}

// ClearBuildCache removes the builder sandboxes that keep the build cache
// and that no build uses.
func (c *Client) ClearBuildCache(ctx context.Context) (*api.BuildCacheClear, error) {
	resp, err := c.api.ClearBuildCacheWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// ExportTemplate returns the image of a template as a tar archive that is an
// OCI image layout and also a Docker archive. The caller must close the
// stream. An image with a secret value or a placeholder gives an *Error with
// the code conflict. An error in the middle breaks the connection, and a
// read of the stream returns an error: do not use such an archive.
func (c *Client) ExportTemplate(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := c.api.ExportTemplate(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}

// PushTemplate starts the operation that copies a template to a registry
// (the kind template.push). The daemon uses the registry credentials of its
// host. Use CancelOperation to stop the push.
func (c *Client) PushTemplate(ctx context.Context, id, destination string) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.PushTemplateWithResponse(ctx, &api.PushTemplateParams{IdempotencyKey: &key},
			api.PushTemplateJSONRequestBody{Template: id, Destination: destination})
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
	})
}
