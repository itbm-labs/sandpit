package sandbox

import (
	"context"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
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
// late to stop its work. When fn panics, the operation fails, and the
// daemon and the other sandboxes run on (callOp).
func (m *manager) runOp(kind, target, sandbox string, fn opFunc) (*Operation, error) {
	return m.startOp(&Operation{Kind: kind, Target: target}, sandbox, fn)
}

// startOp is runOp for an operation that has more than a kind and a target
// from its first state.
func (m *manager) startOp(op *Operation, sandbox string, fn opFunc) (*Operation, error) {
	kind, target := op.Kind, op.Target
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errClosed()
	}
	m.wg.Add(1)
	m.mu.Unlock()

	now := time.Now()
	op.ID, op.State, op.CreatedAt = "op-"+randHex(8), OpPending, now.UTC()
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
		sb, tpl, err := m.callOp(withOpID(ctx, op.ID), op.ID, kind, sandbox, fn)
		m.setOp(op.ID, sandbox, func(o *Operation) {
			// setOp holds opMu, and CancelOperation cancels under opMu.
			// So a cancel either comes before this point and counts, or
			// finds the operation ended.
			delete(m.opCancels, o.ID)
			o.Download = nil
			o.ended = time.Now()
			o.FinishedAt = o.ended.UTC()
			o.Sandbox = publicSandbox(sb)
			m.fillAgentConfig(o.Sandbox)
			o.Template = cloneTemplate(tpl)
			switch {
			case err != nil && opCancelled(ctx):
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

// panicLockWait is the time that callOp waits for the locks of the manager
// after a panic. A test changes it.
var panicLockWait = 5 * time.Second

// callOp calls fn, the work of the operation id for the sandbox with the
// name sandbox, or "". A panic in fn becomes an error of the operation: a
// fault that one sandbox shows must not stop the daemon, which has the
// network of all sandboxes. The daemon log gets the stack.
//
// Only the work that still holds a lock of the manager is an exception:
// each later request would wait for that lock without end. Then the panic
// goes on and ends the daemon. The sandboxes keep running, and the next
// daemon recovers them.
func (m *manager) callOp(ctx context.Context, id, kind, sandbox string, fn opFunc) (sb *Sandbox, tpl *templates.Template, err error) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		msg := cleanText(fmt.Sprint(p), maxErrText)
		m.log.Error("an operation stopped because of an error in the daemon", "op", id, "kind", kind, "sandbox", sandbox,
			"panic", msg, "stack", string(debug.Stack()))
		if !m.locksFree(panicLockWait) {
			panic(p)
		}
		xerr := newError(CodeInternal, "Report this error with the daemon log. Run: sandpit daemon logs", "the operation %s stopped because of an error in the daemon", kind)
		sb, tpl, err = m.afterPanic(sandbox, xerr), nil, xerr
	}()
	return fn(ctx, id)
}

// locksFree tells if m.mu and m.opMu are free at some time in the next
// wait.
func (m *manager) locksFree(wait time.Duration) bool {
	end := time.Now().Add(wait)
	for _, mu := range []*sync.Mutex{&m.mu, &m.opMu} {
		for !mu.TryLock() {
			if time.Now().After(end) {
				return false
			}
			time.Sleep(time.Millisecond)
		}
		mu.Unlock()
	}
	return true
}

// afterPanic gives the sandbox of an operation that stopped with a panic
// the state error, when the operation left it between two states or with a
// repair marker. It returns the sandbox, or nil. The operation gave the
// operation lock free, so another operation can already have the sandbox:
// then it decides about the state.
func (m *manager) afterPanic(name string, cause *Error) *Sandbox {
	m.mu.Lock()
	e := m.byName[name]
	m.mu.Unlock()
	if e == nil {
		return nil
	}
	select {
	case e.lock <- struct{}{}:
		defer unlockEntry(e)
	default:
		sb, _ := m.snapshot(e)
		return sb
	}
	m.update(e, func(s *Sandbox) {
		switch s.State {
		case StateRemoving:
			// Perhaps a part of the data is gone.
			s.State, s.Error, s.Repair = StateError, cause.Message, RepairRemove
		case StateCreating, StateStarting, StateStopping:
			s.State, s.Error = StateError, cause.Message
		default:
			if s.Repair != "" && s.State != StateError {
				s.State, s.Error = StateError, cause.Message
			}
		}
	})
	sb, _ := m.snapshot(e)
	return sb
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

// warnOp adds a warning to an operation (Operation.Warnings).
func (m *manager) warnOp(opID, text string) {
	if text != "" {
		m.setOp(opID, "", func(o *Operation) { o.Warnings = append(o.Warnings, cleanText(text, maxErrText)) })
	}
}

func (m *manager) sandboxOperation(id string) string {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	var first *Operation
	for _, op := range m.ops {
		if op.Target != id || !op.FinishedAt.IsZero() {
			continue
		}
		if first == nil || op.CreatedAt.Before(first.CreatedAt) {
			first = op
		}
	}
	if first == nil {
		return ""
	}
	return first.ID
}

// opIDKey is the key of the operation ID in the context of an operation.
type opIDKey struct{}

func withOpID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, opIDKey{}, id)
}

// downloadBytes returns the function that sets the download of the
// operation that ctx belongs to (templates.PullOptions.Bytes), or nil when
// ctx is not of an operation. It sends no operation event.
func (m *manager) downloadBytes(ctx context.Context) func(done, total int64) {
	id, _ := ctx.Value(opIDKey{}).(string)
	if id == "" {
		return nil
	}
	return func(done, total int64) {
		m.opMu.Lock()
		defer m.opMu.Unlock()
		op := m.ops[id]
		switch {
		case op == nil || !op.FinishedAt.IsZero():
		case total <= 0:
			op.Download = nil
		default:
			op.Download = &Download{DoneBytes: done, TotalBytes: total}
		}
	}
}

func (m *manager) publishOp(sandbox string, op *Operation) {
	if m.bus == nil {
		return
	}
	m.bus.Publish(events.Event{Type: events.TypeOperation, Sandbox: sandbox, Data: op})
}

// pruneOpsLocked removes finished operations that are older than opKeep,
// and the oldest finished operations when there are too many. The age comes
// from the monotonic clock: a client that waits for an operation must still
// get its result when the clock of the host jumps, for example after the
// computer slept. The caller holds m.opMu.
func (m *manager) pruneOpsLocked(now time.Time) {
	for id, op := range m.ops {
		if !op.ended.IsZero() && now.Sub(op.ended) > opKeep {
			delete(m.ops, id)
		}
	}
	for len(m.ops) >= maxOps {
		var oldest *Operation
		for _, op := range m.ops {
			if op.ended.IsZero() {
				continue
			}
			if oldest == nil || op.ended.Before(oldest.ended) {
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
	m.pruneOpsLocked(time.Now())
	op := m.ops[id]
	if op == nil {
		return nil, newError(CodeNotFound, "A finished operation stays for 1 hour.", "no operation %s", quoteKey(id))
	}
	return copyOp(op), nil
}

// copyOp returns a deep copy of an operation.
func copyOp(op *Operation) *Operation {
	c := *op
	c.Warnings = slices.Clone(op.Warnings)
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
	c.Sandboxes = slices.Clone(op.Sandboxes)
	if op.Download != nil {
		d := *op.Download
		c.Download = &d
	}
	if op.Reused != nil {
		r := *op.Reused
		c.Reused = &r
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
