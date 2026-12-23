package client

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the event sinks: the places where the daemon
// sends its events and its audit records. The settings define the sinks.

// EventSinks lists the event sinks and their state. No answer has a
// credential header value.
func (c *Client) EventSinks(ctx context.Context) ([]api.EventSink, error) {
	resp, err := c.api.ListEventSinksWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// PutEventSinkCredential sets the credential headers of the event sink
// name, for example Authorization. The daemon keeps the values in the
// keychain and sends them with each request of the sink. An empty
// cred.Headers removes the credential. No call returns the values, and
// they are not in any error that this call returns.
func (c *Client) PutEventSinkCredential(ctx context.Context, name string, cred api.EventSinkCredential) error {
	if cred.Headers == nil {
		cred.Headers = map[string]string{}
	}
	_, err := withRetry(ctx, func(key string) (struct{}, error) {
		resp, err := c.api.PutEventSinkCredentialWithResponse(ctx, name, &api.PutEventSinkCredentialParams{IdempotencyKey: &key}, cred)
		if err != nil {
			return struct{}{}, c.transportErr(err)
		}
		return struct{}{}, noContent(resp.HTTPResponse, resp.Body)
	})
	return err
}
