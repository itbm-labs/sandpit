package sandbox

import (
	"context"
	"errors"
	"slices"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// Host operations.
//
// A host operation is a long operation of the daemon that its caller runs
// with RunHostOp. The API server runs an OAuth login on the host as a host
// operation of the kind OpSecretLogin. The kinds are in hostKinds:
// OpSecretLogin, OpTemplateSave, OpSandboxImport, OpTemplateImport,
// OpKitPull, OpRecreate and OpMCPLogin. RunHostOp runs the work in the
// background, as for the other operations: Operation returns its state,
// each change of state sends an operation event, and Close cancels it.
//
// CancelOperation cancels an operation that has not ended, when its kind
// is in cancelKinds: all host kinds except OpRecreate, and OpCreate,
// OpAgentUpdate, OpTemplatePull and OpTemplatePush. The context of the operation then ends
// with the cause errOpCancelled. When the work returns an error, the
// operation ends in the state failed, with the code CodeConflict and the
// message "the operation was cancelled", unless the error is a
// pastCancelError. When the work completes in spite of the cancel, for
// example a login that saves its record at that moment, the operation
// succeeds.
//
// A cancelled create removes the new sandbox (runCreate). When the create
// found a sandbox that exists, the cancel stops only the start (runReuse).
//
// After an OAuth login on the host, PushCredential gives the login to the
// sandboxes that use it (credpush.go), and SetOperationSandboxes puts the
// result in the operation.

// errOpCancelled is the cause of the context of a cancelled operation. Its
// text is the error message of the operation.
var errOpCancelled = errors.New("the operation was cancelled")

// opCancelled tells if CancelOperation cancelled the operation with the
// context ctx.
func opCancelled(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errOpCancelled)
}

// pastCancelError is an error of work that a cancel did not stop: the work
// had started its last change. The operation ends with this error and not
// with cancelledError, because the user must know what the work left.
type pastCancelError struct{ error }

func (e *pastCancelError) Unwrap() error { return e.error }

// cancelled tells if the error err of an operation with the context ctx comes
// from its cancel.
func cancelled(ctx context.Context, err error) bool {
	var past *pastCancelError
	return opCancelled(ctx) && !errors.As(err, &past)
}

// cancelledError returns the error of a cancelled operation.
func cancelledError() *Error {
	return &Error{Code: CodeConflict, Message: errOpCancelled.Error()}
}

// hostKinds are the kinds of the operations that RunHostOp runs.
var hostKinds = map[string]bool{
	OpSecretLogin:    true,
	OpTemplateSave:   true,
	OpSandboxImport:  true,
	OpTemplateImport: true,
	OpKitPull:        true,
	OpRecreate:       true,
	OpMCPLogin:       true,
}

// cancelKinds are the kinds of the operations that CancelOperation
// cancels. A recreate cannot be cancelled: it removes the old sandbox
// before it makes the new one. The cancel of a template pull stops the
// download, unless another operation pulls the same template.
var cancelKinds = map[string]bool{
	OpCreate:            true,
	OpSecretLogin:       true,
	OpTemplatePull:      true,
	OpTemplateSave:      true,
	OpTemplatePush:      true,
	OpSandboxImport:     true,
	OpTemplateImport:    true,
	OpKitPull:           true,
	OpMCPLogin:          true,
	OpAgentUpdate:       true,
	OpCheckpointCreate:  true,
	OpCheckpointRestore: true,
	OpFork:              true,
	OpBranch:            true,
}

// cancelHint is the hint of the error for an operation that cannot be
// cancelled.
const cancelHint = "Only a create (" + OpCreate + "), an OAuth login (secret.login or mcp.login), a template pull, save or push " +
	"(template.pull, template.save or template.push), an import (sandbox.import or template.import), a kit pull (kit.pull), an agent " +
	"update (agent.update), a checkpoint (checkpoint.create or checkpoint.restore), a fork (sandbox.fork) or a branch (sandbox.branch) " +
	"can be cancelled."

// loginKinds are the kinds of the operations that SetOperationLogin
// accepts.
var loginKinds = map[string]bool{OpSecretLogin: true, OpMCPLogin: true}

// maxPushes is the largest number of sandboxes that PushCredential works on
// at the same time.
const maxPushes = 8

// RunHostOp starts a host operation and returns its first state. kind is
// a kind of hostKinds (see Host operations). target tells what the
// operation works on; for OpSecretLogin it is "<scope>/<service>".
//
// fn runs in a goroutine. It gets the context of the operation and a copy
// of the operation in the state running, with its ID. fn can show the
// login of an OAuth login with SetOperationLogin. The operation succeeds
// when fn returns nil. When fn returns an error, the operation fails with
// it: a *Error keeps its code, and another error gets CodeInternal. The
// text of the error goes to the log and to the API, so it must not
// contain a secret.
//
// The context ends at Close, and when CancelOperation cancels the
// operation. An error after a cancel makes the operation fail with
// CodeConflict and the message "the operation was cancelled".
func (m *Manager) RunHostOp(kind, target string, fn func(ctx context.Context, op *Operation) error) (*Operation, error) {
	return m.impl.runHostOp(kind, target, fn)
}

// CancelOperation cancels an operation that has not ended, and returns its
// state. The operation ends soon after: see RunHostOp. Only an operation
// of a kind of cancelKinds can be cancelled: OpCreate, OpSecretLogin,
// OpMCPLogin, OpTemplatePull, OpTemplateSave, OpTemplatePush,
// OpSandboxImport, OpTemplateImport, OpKitPull, OpAgentUpdate,
// OpCheckpointCreate, OpCheckpointRestore, OpFork or OpBranch. A cancelled
// create removes the new sandbox. A cancelled template save stops the
// export, and the template store removes the part of the layer that it
// wrote.
//
// The error codes: CodeNotFound for an unknown operation; CodeConflict for
// an operation that has ended, and for an operation of another kind.
func (m *Manager) CancelOperation(id string) (*Operation, error) {
	return m.impl.cancelOperation(id)
}

// SetOperationLogin sets the OAuth login of an operation of the kind
// OpSecretLogin or OpMCPLogin that has not ended. The operation keeps a copy of l. The
// API answers of the operation show the login, but the operation events do
// not (see Operation.Login).
//
// The error codes: CodeNotFound for an unknown operation; CodeInvalid for
// an operation of another kind and for a nil login; CodeConflict for an
// operation that has ended.
func (m *Manager) SetOperationLogin(id string, l *oauth.HostLogin) error {
	return m.impl.setOperationLogin(id, l)
}

// SetOperationSandboxes sets the running sandboxes that got the login of an
// operation of the kind OpSecretLogin that has not ended, with what each of
// them needs (PushCredential). The operation keeps a copy of list.
//
// The error codes are the codes of SetOperationLogin.
func (m *Manager) SetOperationSandboxes(id string, list []CredentialSandbox) error {
	return m.impl.setOperationSandboxes(id, list)
}

func (m *manager) runHostOp(kind, target string, fn func(context.Context, *Operation) error) (*Operation, error) {
	if !hostKinds[kind] {
		return nil, errInvalid("", "the operation kind %s does not run on the host", quoteKey(kind))
	}
	if fn == nil {
		return nil, errInvalid("", "a host operation needs a function")
	}
	return m.runOp(kind, target, "", func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		op, err := m.operation(opID)
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, fn(ctx, op)
	})
}

func (m *manager) cancelOperation(id string) (*Operation, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	op := m.ops[id]
	if op == nil {
		return nil, newError(CodeNotFound, "A finished operation stays for 1 hour.", "no operation %s", quoteKey(id))
	}
	if !op.FinishedAt.IsZero() {
		return nil, newError(CodeConflict, "", "operation %s has ended, so it cannot be cancelled", op.ID)
	}
	cancel := m.opCancels[id]
	if !cancelKinds[op.Kind] || cancel == nil {
		return nil, newError(CodeConflict, cancelHint, "an operation of the kind %s cannot be cancelled", op.Kind)
	}
	// Under opMu: the end of the operation (runOp) sees the cause, or
	// this call sees the end.
	cancel(errOpCancelled)
	m.log.Info("operation cancel requested", "op", op.ID, "kind", op.Kind, "target", op.Target)
	return copyOp(op), nil
}

func (m *manager) setOperationLogin(id string, l *oauth.HostLogin) error {
	if l == nil {
		return errInvalid("", "the login of operation %s is not set", quoteKey(id))
	}
	c := *l
	return m.changeLogin(id, func(op *Operation) { op.Login = &c })
}

func (m *manager) setOperationSandboxes(id string, list []CredentialSandbox) error {
	c := slices.Clone(list)
	return m.changeLogin(id, func(op *Operation) { op.Sandboxes = c })
}

// changeLogin changes an operation of an OAuth login that has not ended.
func (m *manager) changeLogin(id string, change func(op *Operation)) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	op := m.ops[id]
	switch {
	case op == nil:
		return newError(CodeNotFound, "", "no operation %s", quoteKey(id))
	case !loginKinds[op.Kind]:
		return errInvalid("", "operation %s is not an OAuth login", op.ID)
	case !op.FinishedAt.IsZero():
		return newError(CodeConflict, "", "operation %s has ended", op.ID)
	}
	change(op)
	m.opChangedLocked(op, true)
	return nil
}

// entryName returns the name of the sandbox of an entry.
func (m *manager) entryName(e *entry) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return e.sb.Name
}
