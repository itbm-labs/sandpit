package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Time limits of a create after Ctrl-C.
const (
	// createAnswerWait limits the wait for the answer to the create
	// request. The CLI needs the ID of the operation in it.
	createAnswerWait = 30 * time.Second
	// createCancelTimeout limits the call that cancels the create.
	createCancelTimeout = 10 * time.Second
	// createCancelWait limits the wait for the end of a cancelled create.
	// The end includes the remove of the sandbox.
	createCancelWait = 2 * time.Minute
)

// runCreateOp runs the create request req (createOnce). kits are the kits of
// the sandbox, from its agent file and from req (requestKits). When they need
// an approval, runCreateOp can ask and run the request one more time
// (runKitOp).
func (a *app) runCreateOp(ctx context.Context, c *client.Client, req api.SandboxCreate, kits []api.KitRefArgs) (*api.Operation, error) {
	if len(kits) == 0 {
		op, _, err := a.createOnce(ctx, c, req, false)
		return op, err
	}
	return a.runKitOp(ctx, c, kitOp{name: str(req.Name), agent: req.Agent, kits: kits, reject: &req.RejectCapabilities,
		run: func() (*api.Operation, bool, error) { return a.createOnce(ctx, c, req, true) }})
}

// createOnce sends the create request req and waits for the end of the
// operation. Ctrl-C cancels the create, and the daemon removes the new
// sandbox. The result is then an error that tells what happened to the
// sandbox. A second Ctrl-C stops the wait. hasKits tells that the sandbox has
// kits. asked tells that a kit approval of the daemon came.
func (a *app) createOnce(ctx context.Context, c *client.Client, req api.SandboxCreate, hasKits bool) (final *api.Operation, asked bool, err error) {
	ctx, cancel := a.signalContext(ctx)
	defer cancel()
	op, err := a.startCreate(ctx, c, req)
	if err != nil {
		return nil, false, err
	}
	if ctx.Err() == nil {
		if hasKits {
			final, asked, err = a.waitKitOp(ctx, c, op.Id, "create", str(req.Name))
		} else {
			final, err = a.waitOp(ctx, c, op.Id, "create")
		}
		if ctx.Err() == nil {
			return final, asked, err
		}
	}
	return nil, asked, a.cancelCreate(ctx, c, op, str(req.Name))
}

// startCreate sends the create request. The first Ctrl-C, which ends ctx,
// does not stop the request, because the CLI needs the ID of the operation
// to cancel it. The second Ctrl-C does, and so does createAnswerWait.
func (a *app) startCreate(ctx context.Context, c *client.Client, req api.SandboxCreate) (*api.Operation, error) {
	rctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		sctx, scancel := a.signalContext(rctx)
		defer scancel()
		select {
		case <-sctx.Done():
		case <-time.After(createAnswerWait):
		}
		cancel()
	})
	defer stop()
	op, err := c.CreateSandbox(rctx, req)
	if err != nil && rctx.Err() != nil {
		return nil, &cmdError{
			msg:  "the daemon did not answer the create request, so the CLI cannot cancel the create",
			hint: "The daemon can still make the sandbox. Look for it with: sandpit ls",
		}
	}
	if f := client.UnknownField(err); f != "" {
		return nil, a.oldDaemon("use " + createOption(f))
	}
	return op, err
}

// createOption returns the option of create and run that sets the field f of
// the create request, for a message to the user.
func createOption(f string) string {
	switch f {
	case "accounts":
		return "--account"
	case "ports":
		return "--publish"
	case "workdir", "pull":
		return "--" + f
	case "allow_network":
		return "--allow-network"
	case "deny_network":
		return "--deny-network"
	case "restart_policy":
		return "--restart"
	case "idle_timeout_seconds":
		return "--idle-timeout"
	case "auto_remove":
		return "--rm"
	case "model":
		return "--provider and --model"
	case "ask":
		return "--ask"
	case "include":
		return "--include"
	case "include_uncommitted":
		return "--include-uncommitted"
	case "clone_origin":
		return "--no-origin"
	case "caches":
		return "--cache"
	case "cache_scope":
		return "--cache-scope"
	case "worktree_from":
		return "--from"
	}
	return fmt.Sprintf("the setting %q", clean(f))
}

// cancelCreate cancels the create op on the daemon after Ctrl-C, and waits
// for its end. ctx is at its end. The error tells what happened to the
// sandbox, and it has the exit code of the signal when the daemon cancelled
// the create. name is the name in the request, or "".
func (a *app) cancelCreate(ctx context.Context, c *client.Client, op *api.Operation, name string) error {
	ctx = context.WithoutCancel(ctx)
	cctx, cancel := context.WithTimeout(ctx, createCancelTimeout)
	defer cancel()
	target := str(op.Target)
	if name == "" {
		// The daemon chose the name.
		name = target
		if sb, err := c.GetSandbox(cctx, target); err == nil {
			name = sb.Name
		}
	}
	name = clean(name)
	_, err := c.CancelOperation(cctx, op.Id)
	if err != nil {
		cur, gerr := c.GetOperation(cctx, op.Id)
		if gerr != nil || cur.State == api.OperationStatePending || cur.State == api.OperationStateRunning {
			// For example, a daemon of an older version, which cannot
			// cancel a create.
			return &cmdError{
				msg:  fmt.Sprintf("the create of sandbox %s continues, because the daemon did not cancel it: %s", name, oneLine(apiMessage(err))),
				hint: "If you do not need the sandbox, remove it with: sandpit rm -f " + name,
			}
		}
		// The create ended a moment before. The wait gets its result.
	} else {
		a.infof("Cancelling the create of sandbox %s. Press Ctrl-C again to stop the wait.", name)
	}
	wctx, wcancel := a.signalContext(ctx)
	defer wcancel()
	wctx, tcancel := context.WithTimeout(wctx, createCancelWait)
	defer tcancel()
	final, err := c.Wait(wctx, op.Id)
	switch {
	case err == nil:
		return &stopError{
			code: exitInterrupted,
			msg:  fmt.Sprintf("the create of sandbox %s completed before the cancel", name),
			hint: "If you do not need the sandbox, remove it with: sandpit rm -f " + name,
		}
	case wctx.Err() != nil:
		return &stopError{
			code: exitInterrupted,
			msg:  fmt.Sprintf("the create of sandbox %s was cancelled", name),
			hint: "The daemon still removes the sandbox. Look for it with: sandpit ls",
		}
	case !isCancelled(final):
		return err // the create failed before the cancel
	}
	gctx, gcancel := context.WithTimeout(ctx, createCancelTimeout)
	defer gcancel()
	if sb, err := c.GetSandbox(gctx, target); err == nil {
		// The sandbox existed before the command, or the daemon could not
		// remove it.
		msg := fmt.Sprintf("the create was cancelled. Sandbox %s stays, in the state %s", name, clean(string(sb.State)))
		if e := str(sb.Error); e != "" {
			msg += ": " + oneLine(e)
		}
		return &stopError{code: exitInterrupted, msg: msg, hint: "If you do not need the sandbox, remove it with: sandpit rm -f " + name}
	}
	return &stopError{code: exitInterrupted, msg: fmt.Sprintf("the create was cancelled, and sandbox %s was removed", name)}
}
