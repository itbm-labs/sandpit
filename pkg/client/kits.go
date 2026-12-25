package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of kits: the kit library on the host, the kit
// grants, the volumes and host-mount folders of kits, and the kits of a
// sandbox. The names, descriptions and other text of a kit come from the
// kit, so they are untrusted. Show them only as escaped text.

// ListKits lists the kits on the host.
func (c *Client) ListKits(ctx context.Context) ([]api.Kit, error) {
	resp, err := c.api.ListKitsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// PullKit starts the operation that pulls a kit (the kind kit.pull). ref is
// a registry reference, or "oci-layout:PATH[:TAG]" on the daemon host. A
// token with the scope run can pull only a registry reference. Use Wait to
// wait for the kit, and CancelOperation to stop the pull.
func (c *Client) PullKit(ctx context.Context, ref string) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.PullKitWithResponse(ctx, &api.PullKitParams{IdempotencyKey: &key}, api.KitPull{Ref: ref})
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
	})
}

// InspectKit composes kits as a create does, and compares their
// permission surface with the stored grant. It makes no sandbox, and it
// stores no kit and no grant. With a token of the scope run or admin, the
// daemon reads a kit that is not on the host from its registry, and does
// not keep it. With the scope read, a kit that is not on the host gives
// not_found. An oci-layout reference needs the scope admin.
func (c *Client) InspectKit(ctx context.Context, req api.KitInspectRequest) (*api.KitInspection, error) {
	return withRetry(ctx, func(key string) (*api.KitInspection, error) {
		resp, err := c.api.InspectKitWithResponse(ctx, &api.InspectKitParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// RemoveKit removes a kit that no sandbox uses. id is a kit ID, a digest
// or a reference. A kit that a sandbox uses gives an *Error with the code
// conflict (IsConflict).
func (c *Client) RemoveKit(ctx context.Context, id string) error {
	resp, err := c.api.RemoveKitWithResponse(ctx, id)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// ListKitGrants lists the stored kit grants.
func (c *Client) ListKitGrants(ctx context.Context) ([]api.KitGrant, error) {
	resp, err := c.api.ListKitGrantsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// PutKitGrant composes kits and stores a grant for their permission
// surface, as an answer "always" to a kit approval does. A later create
// with the same or a smaller surface needs no approval. When req.Accept is
// set and the surface needs a capability type that is not in it, the
// daemon stores no grant, and the error has the code conflict.
func (c *Client) PutKitGrant(ctx context.Context, req api.KitGrantRequest) (*api.KitGrant, error) {
	return withRetry(ctx, func(key string) (*api.KitGrant, error) {
		resp, err := c.api.PutKitGrantWithResponse(ctx, &api.PutKitGrantParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// DeleteKitGrant removes a kit grant. The next create with these kits asks
// for an approval again.
func (c *Client) DeleteKitGrant(ctx context.Context, id string) error {
	resp, err := c.api.DeleteKitGrantWithResponse(ctx, id)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// ListHostMounts lists the host-mount folders of kits. params can be nil.
func (c *Client) ListHostMounts(ctx context.Context, params *api.ListHostMountsParams) ([]api.HostMount, error) {
	resp, err := c.api.ListHostMountsWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// RemoveHostMount removes a host-mount folder and its content. A folder
// that a sandbox uses gives an *Error with the code conflict.
func (c *Client) RemoveHostMount(ctx context.Context, id string) error {
	resp, err := c.api.RemoveHostMountWithResponse(ctx, id)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// ListVolumes lists the volumes of kits. params can be nil. A block
// volume stays when you remove its sandbox.
func (c *Client) ListVolumes(ctx context.Context, params *api.ListVolumesParams) ([]api.Volume, error) {
	resp, err := c.api.ListVolumesWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// RemoveVolume removes a volume and its data. params can be nil. Set
// params.Sandbox when more than one sandbox has a volume with this name. A
// volume that a running sandbox uses gives an *Error with the code
// conflict.
func (c *Client) RemoveVolume(ctx context.Context, name string, params *api.RemoveVolumeParams) error {
	if params == nil {
		params = &api.RemoveVolumeParams{}
	}
	resp, err := c.api.RemoveVolumeWithResponse(ctx, name, params)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// SandboxKit gets the kits of a sandbox: the kit references, the lock, the
// selection record and the permission surface. A sandbox with no kits
// gives an *Error with the code not_found. The selection record and the
// surface come from the kits, so their text is untrusted.
func (c *Client) SandboxKit(ctx context.Context, id string) (*api.SandboxKit, error) {
	resp, err := c.api.GetSandboxKitWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// RecreateSandbox starts the operation that makes the root disk of a kit
// sandbox again (the kind sandbox.recreate). The daemon resolves the kits
// of the sandbox again, or req.Kits when it is set. The sandbox keeps its
// ID, its volumes and its Docker data. A kit that asks for more than its
// grant needs a kit approval. A recreate cannot be cancelled. Use Wait to
// wait for the end.
func (c *Client) RecreateSandbox(ctx context.Context, id string, req api.SandboxRecreate) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.RecreateSandboxWithResponse(ctx, id, &api.RecreateSandboxParams{IdempotencyKey: &key, SandpitTerminal: c.terminal}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
	})
}
