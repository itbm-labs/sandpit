package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has Move, which moves a sandbox from one daemon to another
// daemon with the calls of moveapi.go.

// MoveStep is a step of Move.
type MoveStep string

// The steps of Move, in their order.
const (
	// MoveStepCheck: Move reads the two daemons, gets the manifest of the
	// sandbox from the source and checks it on the target.
	MoveStepCheck MoveStep = "check"
	// MoveStepStop: Move stops the source sandbox.
	MoveStepStop MoveStep = "stop"
	// MoveStepCopy: Move sends the bundle from the source to the target.
	// MoveProgress.Bytes counts the bytes.
	MoveStepCopy MoveStep = "copy"
	// MoveStepImport: the target makes the sandbox from the bundle, and
	// starts it when it must.
	MoveStepImport MoveStep = "import"
	// MoveStepRemove: Move removes the source sandbox.
	MoveStepRemove MoveStep = "remove"
	// MoveStepRestore: the move failed, and Move starts the source sandbox
	// again.
	MoveStepRestore MoveStep = "restore"
)

// MoveProgress tells what Move does.
type MoveProgress struct {
	Step MoveStep
	// Bytes is the number of bytes of the bundle that Move sent, for
	// MoveStepCopy.
	Bytes int64
	// Detail is the progress text of the import operation, for
	// MoveStepImport, or "".
	Detail string
}

// MoveOptions configure Move. An empty field means the value of the
// source.
type MoveOptions struct {
	// Name is the name of the sandbox on the target.
	Name string
	// Workspace is the workspace of a sandbox in the mode direct or review
	// on the target host: an absolute path on that host. The folder must
	// exist there, because Move does not copy it.
	Workspace string
	// DropMounts leaves out the extra mounts of the sandbox.
	DropMounts bool
	// AllowSensitive accepts a workspace or a mount on the target that is
	// the home folder of the user, that holds it, or that has keys or
	// logins.
	AllowSensitive bool
	// Backend is the backend of the sandbox on the target.
	Backend string
	// Keep keeps the source sandbox. It stays stopped.
	Keep bool
	// Start tells if the target starts the sandbox. nil means: start it
	// when the source sandbox ran.
	Start *bool
	// Force removes the source sandbox also when it has secrets in its
	// own scope, or checkpoints that a user made. They do not move, so the
	// remove deletes them. Without Force and Keep, Move stops with an error
	// that matches ErrSecretsStay or ErrCheckpointsStay, or both, before it
	// changes anything.
	Force bool
	// Progress, when it is set, gets each step. Move calls it from one
	// goroutine at a time.
	Progress func(MoveProgress)
}

// MoveResult is the result of Move.
type MoveResult struct {
	// Sandbox is the sandbox on the target daemon. It has a new ID.
	Sandbox api.Sandbox
	// Warnings tell what the move changed, for example the secrets that
	// did not move. The text is cleaned for a terminal. It is the Message
	// of each item of WarningDetails.
	Warnings []string
	// WarningDetails are the same warnings with their kinds, so that a
	// program can add its own next step.
	WarningDetails []MoveWarning
	// SourceRemoved is true when Move removed the source sandbox.
	SourceRemoved bool
}

// MoveWarningKind is the kind of a MoveWarning.
type MoveWarningKind string

// The kinds of the warnings of Move.
const (
	// MoveWarningTarget is a warning of the target daemon about the new
	// sandbox.
	MoveWarningTarget MoveWarningKind = "target"
	// MoveWarningSourceStopped: with MoveOptions.Keep, the source sandbox
	// ran before the move, and it is stopped now.
	MoveWarningSourceStopped MoveWarningKind = "source_stopped"
	// MoveWarningSourceStays: Move could not remove the source sandbox.
	MoveWarningSourceStays MoveWarningKind = "source_stays"
	// MoveWarningCheckpoints: the remove of the source sandbox deleted its
	// checkpoints, which do not move.
	MoveWarningCheckpoints MoveWarningKind = "checkpoints"
)

// MoveWarning is one warning of Move.
type MoveWarning struct {
	Kind MoveWarningKind
	// Message is the text for a user. It names no command, because Move
	// does not know how the user reaches the source daemon.
	Message string
	// Sandbox is the name of the source sandbox, or "" for
	// MoveWarningTarget.
	Sandbox string
}

// warn adds a warning to the result.
func (r *MoveResult) warn(w MoveWarning) {
	r.Warnings = append(r.Warnings, w.Message)
	r.WarningDetails = append(r.WarningDetails, w)
}

var (
	// ErrSameDaemon tells that the source and the target of a move are the
	// same daemon.
	ErrSameDaemon = errors.New("the source and the target are the same daemon")
	// ErrSecretsStay tells that the source sandbox has secrets in its own
	// scope, which do not move and which the remove of the source deletes.
	// Use MoveOptions.Force or MoveOptions.Keep.
	ErrSecretsStay = errors.New("the sandbox has secrets in its own scope that do not move")
	// ErrCheckpointsStay tells that the source sandbox has checkpoints that
	// a user made. Checkpoints do not move, and the remove of the source
	// deletes them. Use MoveOptions.Force or MoveOptions.Keep.
	ErrCheckpointsStay = errors.New("the sandbox has checkpoints that do not move")
)

// MoveCheckError tells that the target daemon cannot import the sandbox.
// Move changed nothing. The text of the problems is cleaned for a
// terminal.
type MoveCheckError struct {
	// Sandbox is the name of the sandbox on the target.
	Sandbox string
	// Problems are the problems of the import plan of the target.
	Problems []api.ImportProblem
}

func (e *MoveCheckError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the target daemon cannot import sandbox %s", e.Sandbox)
	for i, p := range e.Problems {
		if i == 0 {
			b.WriteString(": ")
		} else {
			b.WriteString("; ")
		}
		b.WriteString(p.Message)
	}
	return b.String()
}

// Limits of Move.
const (
	// maxMoveNames is the largest number of secret names in an error.
	maxMoveNames = 20
	// maxMoveName limits a name from a daemon in a message.
	maxMoveName = 128
	// moveProgressEvery is the shortest time between two reports of
	// MoveStepCopy.
	moveProgressEvery = 250 * time.Millisecond
)

// moveRestoreTimeout limits the start of the source sandbox after a move
// that failed. Tests change it.
var moveRestoreTimeout = 5 * time.Minute

// Move moves the sandbox name (a name or an ID) from the daemon of src to
// the daemon of dst. Both clients must have the admin scope. Move uses the
// calls of the move API in this order:
//
//  1. SystemInfo of both daemons: a move to the same daemon (the same
//     daemon ID) gives an error that matches ErrSameDaemon.
//  2. GetSandbox and ExportManifest on the source.
//  3. CheckImport on the target. Each problem of the plan stops the move
//     with a *MoveCheckError.
//  4. Without Keep and Force, a source sandbox with secrets in its own
//     scope stops the move with an error that matches ErrSecretsStay, and
//     a source sandbox with checkpoints of a user stops it with an error
//     that matches ErrCheckpointsStay.
//  5. Move stops the source sandbox when it runs.
//  6. ExportSandbox on the source streams the bundle into ImportSandbox on
//     the target. Move waits for the import operation. The target starts
//     the sandbox when Start tells it to.
//  7. GetSandbox on the target checks the new sandbox.
//  8. Without Keep, Move removes the source sandbox. A remove that fails
//     gives a warning, not an error.
//
// Until step 5, a failure changes nothing. After step 5, a failure leaves
// the source sandbox as it was: Move starts it again when it ran. The
// target removes the data of an import that failed. When the wait for the
// import stops before the import ends, because ctx ends or the target does
// not answer, Move cancels the import operation.
//
// Secret values and OAuth records never move. The target binds the
// credential services and the custom secrets of the sandbox again with new
// placeholders; set the secrets that it does not have on that host. Move
// ignores the key of WithIdempotencyKey: each request gets its own key.
func Move(ctx context.Context, src, dst *Client, name string, o MoveOptions) (*MoveResult, error) {
	if src == nil || dst == nil {
		return nil, errors.New("a move needs a client for the source and a client for the target")
	}
	if name == "" {
		return nil, errors.New("a move needs the name or the ID of a sandbox")
	}
	ctx = context.WithValue(ctx, idempotencyKeyCtx{}, "")
	m := &mover{src: src, dst: dst, name: name, o: o}
	return m.run(ctx)
}

// mover holds the state of one Move.
type mover struct {
	src, dst *Client
	name     string
	o        MoveOptions
	// id is the ID of the source sandbox.
	id string
	// ran tells that the source sandbox ran, and stopped that Move
	// stopped it.
	ran, stopped bool
	mu           sync.Mutex
}

// report calls the Progress function of the options.
func (m *mover) report(p MoveProgress) {
	if m.o.Progress == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.o.Progress(p)
}

func (m *mover) run(ctx context.Context) (*MoveResult, error) {
	m.report(MoveProgress{Step: MoveStepCheck})
	srcInfo, err := m.src.SystemInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("source daemon: %w", err)
	}
	dstInfo, err := m.dst.SystemInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("target daemon: %w", err)
	}
	if err := needAdmin(srcInfo, "source"); err != nil {
		return nil, err
	}
	if err := needAdmin(dstInfo, "target"); err != nil {
		return nil, err
	}
	dstID := moveValue(dstInfo.DaemonId)
	if dstID == "" {
		return nil, errors.New("the target daemon does not tell its ID, so Move cannot make sure that it is another daemon; update Sandpit on the target host")
	}
	if !slices.Contains(moveValue(dstInfo.Features), api.FeatureSensitiveFolders) {
		// An old target has no check, and it refuses the field.
		m.o.AllowSensitive = false
	}
	if id := moveValue(srcInfo.DaemonId); id != "" && id == dstID {
		return nil, fmt.Errorf("cannot move sandbox %s: %w", cleanText(m.name, maxMoveName), ErrSameDaemon)
	}

	sb, err := m.src.GetSandbox(ctx, m.name)
	if err != nil {
		return nil, fmt.Errorf("source daemon: %w", err)
	}
	m.id = sb.Id
	man, err := m.src.ExportManifest(ctx, m.id)
	if err != nil {
		return nil, fmt.Errorf("source daemon: %w", err)
	}
	if man.Source.DaemonId == dstID {
		return nil, fmt.Errorf("cannot move sandbox %s: %w", cleanText(m.name, maxMoveName), ErrSameDaemon)
	}
	plan, err := m.dst.CheckImport(ctx, api.SandboxImportCheck{
		Manifest:   *man,
		Name:       ptrIfSet(m.o.Name),
		Workspace:  ptrIfSet(m.o.Workspace),
		Backend:    ptrIfSet(m.o.Backend),
		DropMounts: ptrIfTrue(m.o.DropMounts),

		AllowSensitiveFolders: ptrIfTrue(m.o.AllowSensitive),
	})
	if err != nil {
		return nil, fmt.Errorf("target daemon: %w", err)
	}
	if !plan.Ok || len(plan.Problems) > 0 {
		return nil, checkError(plan, m.o.Name, man.Sandbox.Name)
	}
	if !m.o.Keep && !m.o.Force {
		if err := m.checkStay(ctx, sb, man); err != nil {
			return nil, err
		}
	}

	// From here on, the source changes.
	m.ran = sb.State == api.SandboxStateRunning || sb.State == api.SandboxStateStarting
	if sb.State != api.SandboxStateStopped && sb.State != api.SandboxStateError {
		m.report(MoveProgress{Step: MoveStepStop})
		op, err := m.src.StopSandbox(ctx, m.id, nil)
		if err == nil {
			m.stopped = true
			_, err = m.src.Wait(ctx, op.Id)
		}
		if err != nil {
			return m.fail(ctx, fmt.Errorf("source daemon: %w", err))
		}
	}
	start := m.ran
	if m.o.Start != nil {
		start = *m.o.Start
	}

	created, err := m.copy(ctx, plan, start)
	if err != nil {
		return m.fail(ctx, err)
	}

	// The check of the new sandbox.
	key := plan.Name
	if created != nil && created.Id != "" {
		key = created.Id
	}
	got, err := m.dst.GetSandbox(ctx, key)
	if err != nil {
		return m.fail(ctx, fmt.Errorf("target daemon: the import of sandbox %s ended, but the sandbox is not there: %w",
			cleanText(plan.Name, maxMoveName), err))
	}
	res := &MoveResult{Sandbox: *got}
	for _, w := range moveValue(plan.Warnings) {
		res.warn(MoveWarning{Kind: MoveWarningTarget, Message: cleanMessage(w)})
	}
	source := cleanText(sb.Name, maxMoveName)
	if m.o.Keep {
		if m.ran {
			res.warn(MoveWarning{Kind: MoveWarningSourceStopped, Sandbox: source,
				Message: fmt.Sprintf("Sandbox %s on the source daemon is stopped.", source)})
		}
		return res, nil
	}
	m.report(MoveProgress{Step: MoveStepRemove})
	op, err := m.src.RemoveSandbox(ctx, m.id, false)
	if err == nil {
		_, err = m.src.Wait(ctx, op.Id)
	}
	if err != nil {
		res.warn(MoveWarning{Kind: MoveWarningSourceStays, Sandbox: source,
			Message: fmt.Sprintf("Sandbox %s is still on the source daemon (%s).", source, reason(err))})
		return res, nil
	}
	res.SourceRemoved = true
	if n := moveValue(sb.Checkpoints); n > 0 {
		res.warn(MoveWarning{Kind: MoveWarningCheckpoints, Sandbox: source,
			Message: fmt.Sprintf("The checkpoints of sandbox %s do not move. The remove of the sandbox on the source daemon deleted %s.", source, countCheckpoints(n))})
	}
	return res, nil
}

// checkStay refuses the move of a sandbox with data of the user that the
// remove of the source deletes: the secrets of its own scope, and the
// checkpoints that a user made. The daemon made the other checkpoints, and
// also removes them itself. They only give a warning.
func (m *mover) checkStay(ctx context.Context, sb *api.Sandbox, man *api.SandboxBundleManifest) error {
	name := cleanText(m.name, maxMoveName)
	var errs []error
	if secrets := moveValue(man.SandboxSecrets); len(secrets) > 0 {
		errs = append(errs, fmt.Errorf("%w: sandbox %s has %s; they stay on the source daemon, and the remove of the sandbox deletes them; set them on the target, or keep the source sandbox",
			ErrSecretsStay, name, secretList(secrets)))
	}
	if moveValue(sb.Checkpoints) > 0 {
		list, err := m.src.ListCheckpoints(ctx, m.id)
		if err != nil {
			return fmt.Errorf("source daemon: %w", err)
		}
		n := 0
		for _, cp := range list {
			if cp.Reason == api.CheckpointReasonManual {
				n++
			}
		}
		if n > 0 {
			errs = append(errs, fmt.Errorf("%w: you made %s of sandbox %s; the remove of the sandbox on the source daemon deletes them; restore the one that you need before the move, or keep the source sandbox",
				ErrCheckpointsStay, countCheckpoints(n), name))
		}
	}
	return errors.Join(errs...)
}

func countCheckpoints(n int) string {
	if n == 1 {
		return "1 checkpoint"
	}
	return fmt.Sprintf("%d checkpoints", n)
}

// reason returns the text of an error for a warning. A hint of the daemon
// names a command with no --host, so reason leaves it out.
func reason(err error) string {
	var e *Error
	if errors.As(err, &e) && e.Message != "" {
		return cleanText(e.Message, maxMessage)
	}
	return cleanText(err.Error(), maxMessage)
}

// copy streams the bundle of the source sandbox into an import on the
// target, and waits for the import operation. It returns the new sandbox
// of the operation, or nil when the operation does not show it.
func (m *mover) copy(ctx context.Context, plan *api.SandboxImportPlan, start bool) (*api.Sandbox, error) {
	m.report(MoveProgress{Step: MoveStepCopy})
	rc, err := m.src.ExportSandbox(ctx, m.id, ExportOptions{
		NoTemplate: plan.NeedsTemplate != nil && !*plan.NeedsTemplate,
		Disk:       api.ExportSandboxParamsDisk(moveValue(plan.DiskFormat)),
	})
	if err != nil {
		return nil, fmt.Errorf("source daemon: %w", err)
	}
	body := &moveBody{r: rc, report: m.report}
	op, err := m.dst.ImportSandbox(ctx, body, ImportOptions{
		Name:       plan.Name,
		Workspace:  m.o.Workspace,
		Backend:    plan.Backend,
		DropMounts: m.o.DropMounts,
		Start:      start,

		AllowSensitive: m.o.AllowSensitive,
	})
	total, rerr := body.stop()
	rc.Close()
	if err != nil {
		if rerr != nil && ctx.Err() == nil {
			return nil, fmt.Errorf("source daemon: the export of sandbox %s stopped (%s); target daemon: %w",
				cleanText(m.name, maxMoveName), cleanText(rerr.Error(), maxMessage), err)
		}
		return nil, fmt.Errorf("target daemon: %w", err)
	}
	m.report(MoveProgress{Step: MoveStepCopy, Bytes: total})
	m.report(MoveProgress{Step: MoveStepImport})
	done, err := m.dst.Wait(ctx, op.Id, OnProgress(func(op api.Operation) {
		m.report(MoveProgress{Step: MoveStepImport, Detail: cleanText(moveValue(op.Progress), maxMoveName)})
	}))
	if err != nil {
		if done == nil || done.State != api.OperationStateFailed {
			// The wait stopped before the end of the import, because ctx
			// ended or the target did not answer. The import goes on
			// without a client, and Move starts the source again: cancel
			// the import, so that the target does not make a second copy.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			_, _ = m.dst.CancelOperation(cctx, op.Id)
			cancel()
		}
		return nil, fmt.Errorf("target daemon: %w", err)
	}
	return done.Sandbox, nil
}

// fail starts the source sandbox again when Move stopped it, and returns
// err. ctx can be done, so the start uses a new deadline.
func (m *mover) fail(ctx context.Context, err error) (*MoveResult, error) {
	if !m.stopped || !m.ran {
		return nil, err
	}
	m.report(MoveProgress{Step: MoveStepRestore})
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), moveRestoreTimeout)
	defer cancel()
	op, rerr := m.src.StartSandbox(rctx, m.id)
	if rerr == nil {
		_, rerr = m.src.Wait(rctx, op.Id)
	}
	if rerr != nil {
		return nil, fmt.Errorf("%w; sandbox %s did not start again on the source daemon: %s",
			err, cleanText(m.name, maxMoveName), reason(rerr))
	}
	return nil, err
}

// needAdmin refuses a client whose scope is lower than admin.
func needAdmin(info *api.SystemInfo, side string) error {
	if info.Client == nil || info.Client.Scope == api.TokenScopeAdmin {
		return nil
	}
	return &Error{
		Status:  http.StatusForbidden,
		Code:    CodeForbidden,
		Reason:  ReasonInsufficientScope,
		Message: fmt.Sprintf("a move needs the admin scope; the token for the %s daemon has the %s scope", side, cleanText(string(info.Client.Scope), 16)),
		Hint:    "Use a token with the admin scope for both daemons.",
	}
}

// checkError makes the error of a plan with problems.
func checkError(plan *api.SandboxImportPlan, name, source string) error {
	sb := plan.Name
	if sb == "" {
		sb = name
	}
	if sb == "" {
		sb = source
	}
	e := &MoveCheckError{Sandbox: cleanText(sb, maxMoveName)}
	for _, p := range plan.Problems {
		cp := api.ImportProblem{Code: cleanText(p.Code, 64), Message: cleanMessage(p.Message)}
		if p.Hint != nil {
			hint := cleanMessage(*p.Hint)
			cp.Hint = &hint
		}
		e.Problems = append(e.Problems, cp)
	}
	if len(e.Problems) == 0 {
		e.Problems = []api.ImportProblem{{Code: "unknown", Message: "the target daemon gave no reason"}}
	}
	return e
}

// secretList names the secrets for an error: "the secret A" or "the
// secrets A, B and C", at most maxMoveNames names.
func secretList(names []string) string {
	shown := make([]string, 0, min(len(names), maxMoveNames)+1)
	for i, n := range names {
		if i == maxMoveNames {
			shown = append(shown, fmt.Sprintf("%d more", len(names)-maxMoveNames))
			break
		}
		shown = append(shown, cleanText(n, maxMoveName))
	}
	if len(shown) == 1 {
		return "the secret " + shown[0]
	}
	return "the secrets " + strings.Join(shown[:len(shown)-1], ", ") + " and " + shown[len(shown)-1]
}

// moveValue returns *p, or the zero value for nil.
func moveValue[T any](p *T) T {
	var v T
	if p != nil {
		v = *p
	}
	return v
}

// ptrIfSet returns a pointer to s, or nil for "".
func ptrIfSet(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ptrIfTrue returns a pointer to true, or nil for false.
func ptrIfTrue(b bool) *bool {
	if !b {
		return nil
	}
	return &b
}

// moveBody is the body of the import: the export stream of the source. It
// counts the bytes for MoveStepCopy and keeps the first read error. The
// HTTP transport reads it in its own goroutine, also after the import
// request returned.
type moveBody struct {
	r      io.Reader
	report func(MoveProgress)

	mu   sync.Mutex
	n    int64
	last time.Time
	err  error
	// stopped is set when the copy step ended. Then a read reports no
	// progress, so that Progress gets no call after Move returns.
	stopped bool
}

func (b *moveBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && b.err == nil {
		b.err = err
	}
	if now := time.Now(); !b.stopped && n > 0 && now.Sub(b.last) >= moveProgressEvery {
		b.last = now
		// The report holds b.mu, so that stop waits for it.
		b.report(MoveProgress{Step: MoveStepCopy, Bytes: b.n})
	}
	return n, err
}

// stop ends the progress reports of the copy, and returns the number of
// bytes and the first read error of the export stream.
func (b *moveBody) stop() (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	return b.n, b.err
}
