package sandbox

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/itbm/sandpit/internal/events"
	"github.com/itbm/sandpit/internal/templates"
)

// opFunc is the work of an operation. It returns the sandbox or the
// template that the operation shows when it ends.
type opFunc func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error)

// runOp starts an operation in a goroutine and returns its first state.
// sandbox is the sandbox name for the events, or "".
func (m *manager) runOp(kind, target, sandbox string, fn opFunc) (*Operation, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errClosed()
	}
	m.wg.Add(1)
	m.mu.Unlock()

	now := time.Now().UTC()
	op := &Operation{ID: "op-" + randHex(8), Kind: kind, Target: target, State: OpPending, CreatedAt: now}
	m.opMu.Lock()
	m.pruneOpsLocked(now)
	m.ops[op.ID] = op
	first := copyOp(op)
	m.opMu.Unlock()
	m.publishOp(sandbox, copyOp(first))

	go func() {
		defer m.wg.Done()
		if m.opHook != nil {
			m.opHook(kind, target, op.ID)
		}
		m.setOp(op.ID, sandbox, func(o *Operation) { o.State = OpRunning })
		sb, tpl, err := fn(m.ctx, op.ID)
		m.setOp(op.ID, sandbox, func(o *Operation) {
			o.FinishedAt = time.Now().UTC()
			o.Sandbox = publicSandbox(sb)
			o.Template = cloneTemplate(tpl)
			if err != nil {
				o.State = OpFailed
				o.Err = asError(err, CodeInternal)
				m.log.Info("operation failed", "op", o.ID, "kind", o.Kind, "target", o.Target, "err", o.Err.Message)
			} else {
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
	f(op)
	snap := copyOp(op)
	m.opMu.Unlock()
	m.publishOp(sandbox, snap)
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
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.pruneOpsLocked(time.Now().UTC())
	op := m.ops[id]
	if op == nil {
		return nil, newError(CodeNotFound, "A finished operation stays for 1 hour.", "no operation %s", quoteKey(id))
	}
	return copyOp(op), nil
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
