package cli

import (
	"context"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Time limits of a template pull after Ctrl-C.
const (
	// pullAnswerWait limits the wait for the answer to the pull request.
	// The CLI needs the ID of the operation in it.
	pullAnswerWait = 30 * time.Second
	// pullCancelTimeout limits the call that cancels the pull.
	pullCancelTimeout = 10 * time.Second
	// pullCancelWait limits the wait for the end of a cancelled pull.
	pullCancelWait = time.Minute
)

// errPullCancelled is the error of a template pull that Ctrl-C cancelled.
var errPullCancelled = &cmdError{msg: "the pull was cancelled"}

// pullTemplate asks the daemon to pull ref and waits for the end. Ctrl-C
// cancels the pull on the daemon.
func (a *app) pullTemplate(ctx context.Context, c *client.Client, ref string) (*api.Operation, error) {
	ctx, cancel := a.signalContext(ctx)
	defer cancel()
	// Ctrl-C does not stop the short request: the CLI needs the ID of the
	// operation to cancel it.
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), pullAnswerWait)
	op, err := c.PullTemplate(rctx, ref)
	rcancel()
	if err != nil {
		return nil, err
	}
	if ctx.Err() == nil {
		final, err := a.waitOp(ctx, c, op.Id, "pull")
		if ctx.Err() == nil {
			return final, err
		}
	}
	return a.cancelPull(ctx, c, op.Id)
}

// cancelPull cancels the template pull opID on the daemon after Ctrl-C, and
// waits for its end. A second Ctrl-C stops the wait. The error is nil only
// when the pull completed before the cancel.
func (a *app) cancelPull(ctx context.Context, c *client.Client, opID string) (*api.Operation, error) {
	ctx = context.WithoutCancel(ctx)
	cctx, cancel := context.WithTimeout(ctx, pullCancelTimeout)
	_, err := c.CancelOperation(cctx, opID)
	if err != nil {
		cur, gerr := c.GetOperation(cctx, opID)
		if gerr != nil || cur.State == api.OperationStatePending || cur.State == api.OperationStateRunning {
			// For example, a daemon of an older version, which cannot
			// cancel a pull.
			cancel()
			return nil, &cmdError{
				msg:  "the daemon did not cancel the pull, so the download goes on: " + oneLine(apiMessage(err)),
				hint: "Look for the template later with: sandpit template ls. To remove it, run: sandpit template rm REF",
			}
		}
		// The pull ended a moment before. The wait gets its result.
	}
	cancel()
	wctx, wcancel := a.signalContext(ctx)
	defer wcancel()
	wctx, tcancel := context.WithTimeout(wctx, pullCancelWait)
	defer tcancel()
	final, err := c.Wait(wctx, opID)
	switch {
	case err == nil:
		a.infof("The pull completed before the cancel.")
		return final, nil
	case wctx.Err() != nil, isCancelled(final):
		return final, errPullCancelled
	}
	return final, err
}
