package sandbox

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// opFunc is the work of an operation. It returns the sandbox or the
// template that the operation shows when it ends.
type opFunc func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error)

// runOp starts an operation in a goroutine and returns its first state.
// sandbox is the sandbox name for the events, or "".
//
// fn gets the context of the operation. It ends at Close, and when
// CancelOperation cancels the operation (hostops.go). When fn returns an
// error after a cancel, the operation fails with errOpCancelled. When fn
// returns nil after a cancel, the operation succeeds: the cancel came too
// late to stop its work.
func (m *manager) runOp(kind, target, sandbox string, fn opFunc) (*Operation, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errClosed()
	}
	m.wg.Add(1)
	m.mu.Unlock()

	now := time.Now().UTC()
	op := &Operation{ID: "op-" + randHex(8), Kind: kind, Target: target, State: OpPending, CreatedAt: now, Revision: 1, stateRevision: 1}
	ctx, cancel := context.WithCancelCause(m.ctx)
	m.opMu.Lock()
	m.pruneOpsLocked(now)
	m.ops[op.ID] = op
	m.opCancels[op.ID] = cancel
	first := copyOp(op)
	m.opMu.Unlock()
	m.publishOp(sandbox, copyOp(first))

	go func() {
		defer m.wg.Done()
		defer cancel(nil)
		if m.opHook != nil {
			m.opHook(kind, target, op.ID)
		}
		m.setOp(op.ID, sandbox, func(o *Operation) { o.State = OpRunning })
		sb, tpl, err := fn(ctx, op.ID)
		m.setOp(op.ID, sandbox, func(o *Operation) {
			// setOp holds opMu, and CancelOperation cancels under opMu.
			// So a cancel either comes before this point and counts, or
			// finds the operation ended.
			delete(m.opCancels, o.ID)
			o.FinishedAt = time.Now().UTC()
			o.Sandbox = publicSandbox(sb)
			o.Template = cloneTemplate(tpl)
			switch {
			case err != nil && errors.Is(context.Cause(ctx), errOpCancelled):
				o.State = OpFailed
				o.Err = cancelledError()
				m.log.Info("operation cancelled", "op", o.ID, "kind", o.Kind, "target", o.Target)
			case err != nil:
				o.State = OpFailed
				o.Err = asError(err, CodeInternal)
				m.log.Info("operation failed", "op", o.ID, "kind", o.Kind, "target", o.Target, "err", o.Err.Message)
			default:
				o.State = OpSucceeded
			}
		})
	}()
	return first, nil
}

// setOp changes an operation and sends an operation event.
func (m *manager) setOp(id, sandbox string, f func(*Operation)) {
	m.opMu.Lock()
	op := m.ops[id]
	if op == nil {
		m.opMu.Unlock()
		return
	}
	state, progress := op.State, op.Progress
	f(op)
	if op.State != state {
		m.opChangedLocked(op, true)
	} else if op.Progress != progress {
		m.opChangedLocked(op, false)
	}
	snap := copyOp(op)
	m.opMu.Unlock()
	m.publishOp(sandbox, snap)
}

// opChangedLocked gives op a new revision, and wakes the calls that wait for
// an operation. state tells that more than the progress text changed. The
// caller holds m.opMu.
func (m *manager) opChangedLocked(op *Operation, state bool) {
	op.Revision++
	if state {
		op.stateRevision = op.Revision
	}
	close(m.opChange)
	m.opChange = make(chan struct{})
}

// progress returns a function that sets the progress text of an operation.
func (m *manager) progress(opID, sandbox string) func(string) {
	return func(s string) {
		s = cleanText(s, 256)
		m.setOp(opID, sandbox, func(o *Operation) { o.Progress = s })
	}
}

func (m *manager) publishOp(sandbox string, op *Operation) {
	if m.bus == nil {
		return
	}
	m.bus.Publish(events.Event{Type: events.TypeOperation, Sandbox: sandbox, Data: op})
}

// pruneOpsLocked removes finished operations that are older than opKeep,
// and the oldest finished operations when there are too many. The caller
// holds m.opMu.
func (m *manager) pruneOpsLocked(now time.Time) {
	for id, op := range m.ops {
		if !op.FinishedAt.IsZero() && now.Sub(op.FinishedAt) > opKeep {
			delete(m.ops, id)
		}
	}
	for len(m.ops) >= maxOps {
		var oldest *Operation
		for _, op := range m.ops {
			if op.FinishedAt.IsZero() {
				continue
			}
			if oldest == nil || op.FinishedAt.Before(oldest.FinishedAt) {
				oldest = op
			}
		}
		if oldest == nil {
			return
		}
		delete(m.ops, oldest.ID)
	}
}

func (m *manager) operation(id string) (*Operation, error) {
	op, _, err := m.watchOperation(id)
	return op, err
}

// watchOperation returns an operation, and a channel that closes at the next
// change of an operation.
func (m *manager) watchOperation(id string) (*Operation, <-chan struct{}, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.pruneOpsLocked(time.Now().UTC())
	op := m.ops[id]
	if op == nil {
		return nil, nil, newError(CodeNotFound, "A finished operation stays for 1 hour.", "no operation %s", quoteKey(id))
	}
	return copyOp(op), m.opChange, nil
}

func (m *manager) waitOperation(ctx context.Context, id string, revision int64, timeout time.Duration) (*Operation, error) {
	end := time.NewTimer(timeout)
	defer end.Stop()
	// A download changes its progress text many times in a second. The gap
	// joins these changes, so that a client that follows the operation does
	// not send a request for each one.
	gap := time.NewTimer(opProgressGap)
	defer gap.Stop()
	gapOver := false
	for {
		op, changed, err := m.watchOperation(id)
		if err != nil {
			return nil, err
		}
		switch {
		case !op.FinishedAt.IsZero(), op.stateRevision > revision, op.Revision < revision:
			return op, nil
		case op.Revision != revision && gapOver:
			return op, nil
		}
		select {
		case <-changed:
		case <-gap.C:
			gapOver = true
		case <-end.C:
			return op, nil
		case <-ctx.Done():
			return op, nil
		}
	}
}

// copyOp returns a deep copy of an operation.
func copyOp(op *Operation) *Operation {
	c := *op
	if op.Err != nil {
		e := *op.Err
		c.Err = &e
	}
	c.Sandbox = cloneSandbox(op.Sandbox)
	c.Template = cloneTemplate(op.Template)
	if op.Login != nil {
		l := *op.Login
		c.Login = &l
	}
	return &c
}

// cloneTemplate returns a deep copy of a template.
func cloneTemplate(t *templates.Template) *templates.Template {
	if t == nil {
		return nil
	}
	c := *t
	c.Refs = slices.Clone(t.Refs)
	c.Config.Env = slices.Clone(t.Config.Env)
	c.Config.Entrypoint = slices.Clone(t.Config.Entrypoint)
	c.Config.Cmd = slices.Clone(t.Config.Cmd)
	c.Config.Labels = maps.Clone(t.Config.Labels)
	return &c
}
