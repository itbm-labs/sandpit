package client

import (
	"context"
	"io"
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The conversations of the agents that the daemon keeps on the host. Their
// titles, texts and files come from sandboxes, so they are untrusted.

// ListHistory lists the conversations, the last one first. params can be
// nil.
func (c *Client) ListHistory(ctx context.Context, params *api.ListHistoryParams) ([]api.HistoryEntry, error) {
	resp, err := c.api.ListHistoryWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// RemoveHistory removes a conversation from the host. id is its ID, or the
// start of its ID.
func (c *Client) RemoveHistory(ctx context.Context, id string) error {
	resp, err := c.api.RemoveHistoryWithResponse(ctx, id)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// HistoryTranscript returns a conversation as Markdown. The caller must
// close it.
func (c *Client) HistoryTranscript(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := c.api.GetHistoryTranscript(ctx, id)
	return c.historyBody(resp, err)
}

// HistoryFiles returns the files of a conversation as a tar stream. The
// caller must close it.
func (c *Client) HistoryFiles(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := c.api.GetHistoryFiles(ctx, id)
	return c.historyBody(resp, err)
}

func (c *Client) historyBody(resp *http.Response, err error) (io.ReadCloser, error) {
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}

// RestoreHistory copies a conversation to a running sandbox with the same
// agent. The text of the conversation can hold instructions of an attacker
// for the agent, so call it only when the user asks for it.
func (c *Client) RestoreHistory(ctx context.Context, id, sandbox string) error {
	resp, err := c.api.RestoreHistoryWithResponse(ctx, id, api.HistoryRestore{Sandbox: sandbox})
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}
