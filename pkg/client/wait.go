package client

import (
	"context"
	"fmt"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// WaitOption changes Wait.
type WaitOption func(*waitConfig)

type waitConfig struct {
	progress func(api.Operation)
}

// OnProgress sets a function that Wait calls each time the state or the
// progress text of the operation changes.
func OnProgress(fn func(op api.Operation)) WaitOption {
	return func(w *waitConfig) { w.progress = fn }
}

// Wait polls a long operation until it succeeds or fails. The interval
// starts short and grows to the longest interval (see WithPollInterval).
//
// Wait returns the final operation. For a failed operation it also returns
// an *Error with the code and the message of the operation error.
func (c *Client) Wait(ctx context.Context, opID string, opts ...WaitOption) (*api.Operation, error) {
	var cfg waitConfig
	for _, o := range opts {
		o(&cfg)
	}
	delay := c.pollMin
	var lastState api.OperationState
	lastProgress := ""
	first := true
	for {
		op, err := c.GetOperation(ctx, opID)
		if err != nil {
			return nil, err
		}
		progress := ""
		if op.Progress != nil {
			progress = *op.Progress
		}
		if cfg.progress != nil && (first || op.State != lastState || progress != lastProgress) {
			cfg.progress(*op)
		}
		first = false
		lastState, lastProgress = op.State, progress
		switch op.State {
		case api.OperationStateSucceeded:
			return op, nil
		case api.OperationStateFailed:
			if op.Error != nil {
				return op, fromAPIError(op.Error)
			}
			return op, &Error{Status: 500, Code: CodeInternal, Message: fmt.Sprintf("operation %s failed", op.Kind)}
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return op, ctx.Err()
		case <-t.C:
		}
		delay = delay * 3 / 2
		if delay > c.pollMax {
			delay = c.pollMax
		}
	}
}
