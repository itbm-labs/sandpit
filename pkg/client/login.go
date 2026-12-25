package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of OAuth logins on the host. The tokens stay on
// the host, and no answer has a token.

// StartSecretLogin starts the operation of an OAuth login on the host for
// the credential service name. scope is "global" or a sandbox name. The
// Login field of the operation tells what to do: open AuthorizeUrl in a
// browser (methods browser and manual), or type UserCode on the page
// VerificationUri (method device). For the method manual, give the code
// that the provider shows with SubmitOperationCode. Use Wait to wait for
// the end of the login, and CancelOperation to stop it.
func (c *Client) StartSecretLogin(ctx context.Context, scope, name string, req api.SecretLoginRequest) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.StartSecretLoginWithResponse(ctx, scope, name, &api.StartSecretLoginParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
}

// SubmitOperationCode gives the authorisation code of a manual OAuth login
// to the operation id. An operation that does not wait for a code gives an
// *Error with the code conflict. The code is not in any error that this
// call returns.
func (c *Client) SubmitOperationCode(ctx context.Context, id, code string) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.SubmitOperationCodeWithResponse(ctx, id, &api.SubmitOperationCodeParams{IdempotencyKey: &key}, api.LoginCode{Code: code})
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON200 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON200, nil
	})
}

// CancelOperation cancels an operation that has not ended. These kinds can
// be cancelled: sandbox.create, secret.login, mcp.login, template.pull,
// template.save, sandbox.import, template.import and kit.pull. The operation
// then ends in the state failed, with the code conflict. Another operation
// gives an *Error with the code conflict (IsConflict), and so does a
// sandbox.create or a template.pull on an older daemon.
//
// The cancel of a sandbox.create removes the new sandbox. When the create
// found a sandbox that exists, the sandbox stays, and only its start stops.
func (c *Client) CancelOperation(ctx context.Context, id string) (*api.Operation, error) {
	resp, err := c.api.CancelOperationWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON202 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON202, nil
}
