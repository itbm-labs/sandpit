package cli

import (
	"context"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The work of an operation runs on the daemon, so the end of the CLI does
// not stop it. A command that starts a long operation cancels it after
// Ctrl-C (cancelOp), and tells the user when the daemon continues.

const (
	// opStartTimeout limits the request that starts an operation after
	// Ctrl-C. The daemon only checks the request before it answers.
	opStartTimeout = 30 * time.Second
	// opCancelWait limits the cancel of an operation and the wait for its
	// end.
	opCancelWait = 30 * time.Second
)

// startContext returns a context for the request that starts an operation.
// It ends opStartTimeout after ctx: Ctrl-C does not stop the request,
// because the CLI needs the ID of the operation to cancel it.
func startContext(ctx context.Context) (context.Context, context.CancelFunc) {
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-sctx.Done():
		case <-time.After(opStartTimeout):
			cancel()
		}
	})
	return sctx, func() {
		stop()
		cancel()
	}
}

// cancelTexts are the texts of cancelOp.
type cancelTexts struct {
	// what names the operation, for example "template pull".
	what string
	// done is the hint after the cancel.
	done string
	// goesOn is the hint when the daemon continues the operation.
	goesOn string
}

// ended tells if an operation has ended.
func ended(op *api.Operation) bool {
	return op != nil && (op.State == api.OperationStateSucceeded || op.State == api.OperationStateFailed)
}

// cancelOp cancels the operation opID on the daemon after Ctrl-C, and waits
// for its end. A second Ctrl-C stops the wait. It returns the final
// operation and no error when the operation completed before the cancel. If
// not, the error tells if the daemon stopped the operation, or continues
// it. An older daemon does not cancel each kind of operation.
func (a *app) cancelOp(ctx context.Context, c *client.Client, opID string, t cancelTexts) (*api.Operation, error) {
	a.infof("Cancelling the %s...", t.what)
	wctx, stop := a.signalContext(context.WithoutCancel(ctx))
	defer stop()
	wctx, cancel := context.WithTimeout(wctx, opCancelWait)
	defer cancel()
	if _, err := c.CancelOperation(wctx, opID); err != nil {
		op, gerr := c.GetOperation(wctx, opID)
		if gerr != nil || !ended(op) {
			return nil, &cmdError{msg: "cannot cancel the " + t.what + ": " + oneLine(apiMessage(err)), hint: t.goesOn}
		}
	}
	final, err := c.Wait(wctx, opID)
	switch {
	case err == nil:
		a.infof("The %s completed before the cancel.", t.what)
		return final, nil
	case isCancelled(final):
		return final, &stopError{code: exitInterrupted, msg: "the " + t.what + " was cancelled", hint: t.done}
	case !ended(final):
		return final, &stopError{code: exitInterrupted, msg: "the daemon did not stop the " + t.what + " yet: " + oneLine(apiMessage(err)), hint: t.goesOn}
	}
	return final, err
}

// waitCancel waits for an operation, as waitOp does. When ctx ends during
// the wait, it cancels the operation (cancelOp).
func (a *app) waitCancel(ctx context.Context, c *client.Client, opID, what string, t cancelTexts) (*api.Operation, error) {
	op, err := a.waitOp(ctx, c, opID, what)
	if ctx.Err() == nil || ended(op) {
		return op, err
	}
	return a.cancelOp(ctx, c, opID, t)
}

// opWarnings shows the warnings of an operation. The warnings of a sandbox
// are in the sandbox (showWarnings).
func (a *app) opWarnings(op *api.Operation) {
	for _, w := range strs(op.Warnings) {
		a.warnf("%s", oneLine(w))
	}
}
