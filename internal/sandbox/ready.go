package sandbox

import (
	"context"
	"net"
	"path/filepath"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/templates"
)

const (
	// readyNotice is the time that a start waits for the guest before its
	// progress text tells what the guest does, and then the time between
	// two such texts.
	readyNotice = time.Second
	// readyRetryMin and readyRetryMax are the waits between two tries to
	// reach a guest agent that does not answer yet.
	readyRetryMin = 20 * time.Millisecond
	readyRetryMax = time.Second
	// maxBootStep is the largest length of the name of a boot step.
	maxBootStep = 80
)

// openStream sends req on a new stream of c. It returns when ctx ends, also
// when the guest does not answer. The guest agent drops a request that waits
// for the boot steps when its stream closes (guestproto.Client.CallContext).
func openStream(ctx context.Context, c *guestproto.Client, req guestproto.Request) (net.Conn, guestproto.Response, error) {
	type result struct {
		st   net.Conn
		resp guestproto.Response
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		// StreamContext can still wait after the end of ctx, for a new
		// stream or for the write of the close.
		st, resp, err := c.StreamContext(ctx, req)
		ch <- result{st, resp, err}
	}()
	select {
	case r := <-ch:
		return r.st, r.resp, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.st != nil {
				r.st.Close()
			}
		}()
		return nil, guestproto.Response{}, ctx.Err()
	}
}

// readyLoop waits until the boot steps of the guest agent ended, and then
// closes rt.ready. Each guest agent, also an older one, answers a status
// call only after its boot steps, so the first answer tells that the guest
// is ready.
func (rt *runtime) readyLoop() {
	limit := rt.m.startTimeout
	backoff := readyRetryMin
	for {
		ctx, cancel := context.WithTimeout(rt.ctx, limit)
		resp, err := rt.call(ctx, guestproto.Request{
			Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID, TimeoutMS: int(limit / time.Millisecond),
		})
		if ctx.Err() != nil {
			// The guest agent holds the call: ask again at once.
			backoff = readyRetryMin
		}
		cancel()
		if err == nil || resp.Error != "" && guestCallError(rt.name, resp, err).Code != CodeConflict {
			// A refusal is an answer too, for example "no exec agent".
			// The code is a conflict for "not ready" and "shutting down".
			close(rt.ready)
			return
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, readyRetryMax)
	}
}

// readyRuntime returns the runtime of a running sandbox when its guest is
// ready (waitReady).
func (m *manager) readyRuntime(ctx context.Context, e *entry) (*runtime, *Error) {
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := rt.waitReady(ctx, nil); xerr != nil {
		return nil, xerr
	}
	return rt, nil
}

// waitReady waits until the guest is ready, for at most the start limit. A
// client that goes away in that time (ctx) leaves nothing in the guest that
// runs later. progress, when it is not nil, gets a text that tells what the
// guest does when the wait takes more than readyNotice.
func (rt *runtime) waitReady(ctx context.Context, progress func(string)) *Error {
	select {
	case <-rt.ready:
		return nil
	default:
	}
	limit := time.NewTimer(rt.m.startTimeout)
	defer limit.Stop()
	notice := time.NewTimer(readyNotice)
	defer notice.Stop()
	for {
		select {
		case <-rt.ready:
			return nil
		case <-ctx.Done():
			return asError(ctx.Err(), CodeUnavailable)
		case <-rt.ctx.Done():
			return errNotRunning(rt.name)
		case <-limit.C:
			return rt.errNotReady(ctx)
		case <-notice.C:
			if progress != nil {
				text := "waiting for the guest"
				if step := rt.bootStep(ctx); step != "" {
					text += ": " + step
				}
				progress(text)
				notice.Reset(readyNotice)
			}
		}
	}
}

// errNotReady is the error of a wait that reached the start limit.
func (rt *runtime) errNotReady(ctx context.Context) *Error {
	hint := "Wait, then try again. If the sandbox does not get ready, see its log: " + rt.m.guestLog(rt.id)
	limit := rt.m.startTimeout
	if step := rt.bootStep(ctx); step != "" {
		return newError(CodeUnavailable, hint, "sandbox %s is not ready after %s: the guest is still at the step %q", rt.name, limit, step)
	}
	return newError(CodeUnavailable, hint, "sandbox %s is not ready after %s", rt.name, limit)
}

// bootStep asks the guest agent which boot step runs. It returns "" when no
// step runs, or when the guest agent does not tell it. The text comes from
// the guest, so it is cleaned.
func (rt *runtime) bootStep(ctx context.Context) string {
	cctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	go func() {
		select {
		case <-rt.ready:
			cancel()
		case <-cctx.Done():
		}
	}()
	resp, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpHealth})
	if err != nil {
		return ""
	}
	return cleanText(resp.Boot, maxBootStep)
}

// guestLog returns the path of the log of the helper and the guest agent of
// a sandbox.
func (m *manager) guestLog(id string) string {
	return filepath.Join(m.paths.SandboxRuntimeDir(id), "vmm.log")
}

// withGuestReady returns fn with a wait for the guest at its end
// (awaitGuest). fn releases the operation lock before it returns.
func (m *manager) withGuestReady(e *entry, fn opFunc) opFunc {
	return func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		sb, tpl, err := fn(ctx, opID)
		if err != nil {
			return sb, tpl, err
		}
		err = m.awaitGuest(ctx, e, opID)
		out, _ := m.snapshot(e)
		if sb != nil {
			out.PortStatus = sb.PortStatus
		}
		return out, tpl, err
	}
}

// awaitGuest is the last part of an operation that started the sandbox e: it
// waits until the guest is ready, so that the next command starts at once.
// The caller does not hold the operation lock, so that a stop or a remove
// does not wait for a guest that hangs.
//
// A guest that is not ready at the start limit does not fail the operation:
// the sandbox runs, and the next command waits again and reports the
// problem.
func (m *manager) awaitGuest(ctx context.Context, e *entry, opID string) error {
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return nil // nothing started, or another operation stopped it
	}
	xerr = rt.waitReady(ctx, m.progress(opID, rt.name))
	switch {
	case xerr == nil:
		return nil
	case ctx.Err() != nil:
		// The daemon stops. The sandbox keeps running.
		return nil
	case rt.ctx.Err() != nil:
		// Wait for the operation that stopped the sandbox: it sets the
		// reason.
		if err := lockEntry(ctx, e); err != nil {
			return nil
		}
		sb, _ := m.snapshot(e)
		unlockEntry(e)
		msg := sb.Error
		if msg == "" {
			msg = "the sandbox stopped"
		}
		return newError(CodeConflict, "See the log: "+m.guestLog(rt.id), "sandbox %s did not get ready: %s", rt.name, msg)
	}
	m.log.Warn("the guest is not ready", "sandbox", rt.name, "err", xerr.Message)
	return nil
}
