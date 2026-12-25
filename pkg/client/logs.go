package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// LogOptions select the log entries of SandboxLogs.
type LogOptions struct {
	// Source selects one source. Empty means all sources.
	Source api.SandboxLogSource
	// Tail is the number of the last entries of each source. Nil means all
	// entries.
	Tail *int
	// Follow waits for new entries until the sandbox stops.
	Follow bool
}

// SandboxLogs reads the logs of a sandbox: the output of its agent, and the
// log of its helper process. It calls fn for each entry, in the sequence of
// their time. It returns the error of fn, and nil at the end of the logs. The
// daemon keeps the logs after the sandbox stops. An older daemon does not
// have the call (IsUnknownCall).
//
// The messages are untrusted data of the sandbox. The daemon removes the
// control characters from them.
func (c *Client) SandboxLogs(ctx context.Context, id string, o LogOptions, fn func(api.SandboxLogEntry) error) error {
	params := &api.GetSandboxLogsParams{Tail: o.Tail}
	if o.Source != "" {
		params.Source = &o.Source
	}
	if o.Follow {
		params.Follow = &o.Follow
	}
	resp, err := c.api.GetSandboxLogs(ctx, id, params)
	if err != nil {
		return c.transportErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return readError(resp)
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var e api.SandboxLogEntry
		switch err := dec.Decode(&e); {
		case errors.Is(err, io.EOF):
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			return fmt.Errorf("read the logs of the sandbox: %w", err)
		}
		if err := fn(e); err != nil {
			return err
		}
	}
}
