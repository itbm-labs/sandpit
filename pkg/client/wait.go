package client

import (
	"context"
	"fmt"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// operationWait is the time that one request of Wait waits for a change of
// the operation, in seconds. It is shorter than the idle time after which
// many proxies close a connection (60 s).
const operationWait = 30

// operationWait returns the wait of one request of Wait, in seconds. An
// ssh:// host has at most maxSSHConns connections, and a request that waits
// would keep one of them from the other calls. So Wait polls such a host.
func (c *Client) operationWait() int {
	if c.host.kind == hostSSH {
		return 0
	}
	return operationWait
}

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

// Wait waits until a long operation succeeds or fails. The daemon answers
// each request when the operation changes. With an ssh:// host, and with an
// older daemon, which does not wait, Wait polls the operation: the interval
// starts short and grows to the longest interval (see WithPollInterval).
//
// Wait returns the final operation. For a failed operation it also returns
// an *Error with the code and the message of the operation error. When ctx
// ends, Wait returns the last operation that it got, or nil, and the error
// of ctx.
func (c *Client) Wait(ctx context.Context, opID string, opts ...WaitOption) (*api.Operation, error) {
	var cfg waitConfig
	for _, o := range opts {
		o(&cfg)
	}
	delay := c.pollMin
	wait := c.operationWait()
	var revision int64
	var last *api.Operation
	for {
		start := time.Now()
		op, err := c.getOperation(ctx, opID, &api.GetOperationParams{Wait: &wait, Revision: &revision})
		if err != nil {
			if last != nil && ctx.Err() != nil {
				return last, ctx.Err()
			}
			return nil, err
		}
		if cfg.progress != nil && (last == nil || op.State != last.State || progressText(op) != progressText(last)) {
			cfg.progress(*op)
		}
		last = op
		switch op.State {
		case api.OperationStateSucceeded:
			return op, nil
		case api.OperationStateFailed:
			if op.Error != nil {
				return op, fromAPIError(op.Error)
			}
			return op, &Error{Status: 500, Code: CodeInternal, Message: fmt.Sprintf("operation %s failed", op.Kind)}
		}
		if op.Revision != nil && wait > 0 {
			// An answer with nothing new comes at the end of the wait. When it
			// comes sooner, the daemon stops: do not send requests in a loop.
			if *op.Revision != revision || time.Since(start) >= delay {
				revision = *op.Revision
				continue
			}
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return op, ctx.Err()
		case <-t.C:
		}
		delay = min(delay*3/2, c.pollMax)
	}
}

func progressText(op *api.Operation) string {
	if op.Progress == nil {
		return ""
	}
	return *op.Progress
}
