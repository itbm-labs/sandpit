package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the credential helpers: the programs
// sandpit-credential-<name> that give secret values to the daemon, for
// example from a password manager or a cloud secret manager.

// SetSecretHelper makes the secret name in scope come from a credential
// helper. scope is "global" or a sandbox name. name is a built-in service,
// or a custom secret. The daemon runs the helper
// sandpit-credential-<ref.Helper> with ref.Key when it needs the value,
// and keeps the value in memory for ref.CacheSeconds. The daemon never
// returns the value. A later PutSecret of this secret gives an *Error with
// the code conflict: remove the secret first.
func (c *Client) SetSecretHelper(ctx context.Context, scope, name string, ref api.SecretHelperRef) (*api.Secret, error) {
	return withRetry(ctx, func(key string) (*api.Secret, error) {
		resp, err := c.api.PutSecretHelperWithResponse(ctx, scope, name, &api.PutSecretHelperParams{IdempotencyKey: &key}, ref)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// SecretHelpers lists the credential helpers that the daemon finds.
func (c *Client) SecretHelpers(ctx context.Context) ([]api.SecretHelper, error) {
	resp, err := c.api.ListSecretHelpersWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// SecretHelperKeys lists the keys that the credential helper name can
// give. The daemon runs the helper with the verb list. The answer has no
// values. The keys and their descriptions come from the helper, so they
// are untrusted text.
func (c *Client) SecretHelperKeys(ctx context.Context, name string) ([]api.SecretHelperKey, error) {
	resp, err := c.api.ListSecretHelperKeysWithResponse(ctx, name)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}
